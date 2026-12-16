package verif

import (
	"net/http"
	"unicode/utf8"

	"javsp-go/internal/discovery"
)

// verificationPublic is discovery_api._verification_public in declaration
// order (id, operation_id, state, source, period, page, host, session_id,
// started_at, expires_at, version, import_scope, phase, viewable,
// needs_interaction, terminal_reason, error, error_code).
type verificationPublic struct {
	ID               string `json:"id"`
	OperationID      string `json:"operation_id"`
	State            string `json:"state"`
	Source           string `json:"source"`
	Period           string `json:"period"`
	Page             int    `json:"page"`
	Host             string `json:"host"`
	SessionID        string `json:"session_id"`
	StartedAt        string `json:"started_at"`
	ExpiresAt        string `json:"expires_at"`
	Version          string `json:"version"`
	ImportScope      string `json:"import_scope"`
	Phase            string `json:"phase"`
	Viewable         bool   `json:"viewable"`
	NeedsInteraction bool   `json:"needs_interaction"`
	TerminalReason   string `json:"terminal_reason"`
	Error            string `json:"error"`
	ErrorCode        string `json:"error_code"`
}

// server validation limits of RankingVerificationBody.
const (
	verificationSourceMaxLength = 200
	verificationPeriodMaxLength = 32
)

// verification flow selection messages raised before the browser is touched
// (HTTP 422 in Python). Everything else from Begin (browser unavailable/busy)
// keeps HTTP 409.
var verificationValidationMessages = map[string]bool{
	"该来源不支持人工验证":    true,
	"该来源没有可验证的榜单地址": true,
}

// publicFromMap projects the registry's public dict onto the frozen struct.
func publicFromMap(public map[string]any) verificationPublic {
	text := func(key string) string {
		value, _ := public[key].(string)
		return value
	}
	flag := func(key string) bool {
		value, _ := public[key].(bool)
		return value
	}
	page := 1
	switch value := public["page"].(type) {
	case int:
		if value != 0 {
			page = value
		}
	case float64:
		if value != 0 {
			page = int(value)
		}
	}
	return verificationPublic{
		ID: text("id"), OperationID: text("operation_id"), State: text("state"),
		Source: text("source"), Period: text("period"), Page: page, Host: text("host"),
		SessionID: text("session_id"), StartedAt: text("started_at"), ExpiresAt: text("expires_at"),
		Version: text("version"), ImportScope: text("import_scope"), Phase: text("phase"),
		Viewable: flag("viewable"), NeedsInteraction: flag("needs_interaction"),
		TerminalReason: text("terminal_reason"), Error: text("error"), ErrorCode: text("error_code"),
	}
}

// parseVerificationBody mirrors RankingVerificationBody (strict, extra=forbid):
// {"source": str 1..200, "period": str 1..32} with no other keys.
func parseVerificationBody(body map[string]any) (source, period string, ok bool) {
	if len(body) != 2 {
		return "", "", false
	}
	rawSource, hasSource := body["source"]
	rawPeriod, hasPeriod := body["period"]
	if !hasSource || !hasPeriod {
		return "", "", false
	}
	source, sourceOK := rawSource.(string)
	period, periodOK := rawPeriod.(string)
	if !sourceOK || !periodOK {
		return "", "", false
	}
	if count := utf8.RuneCountInString(source); count < 1 || count > verificationSourceMaxLength {
		return "", "", false
	}
	if count := utf8.RuneCountInString(period); count < 1 || count > verificationPeriodMaxLength {
		return "", "", false
	}
	return source, period, true
}

// startVerificationHandler mirrors start_ranking_verification
// (POST /api/discovery/rankings/verification, 202).
func (s *Service) startVerificationHandler(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyMap(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	source, period, ok := parseVerificationBody(body)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	record, _, err := s.Registry.Begin(source, period)
	if err != nil {
		message := err.Error()
		if message == "" {
			message = "人工验证浏览器无法启动"
		}
		status := http.StatusConflict
		if discovery.IsSelectionError(err) && verificationValidationMessages[message] {
			status = http.StatusUnprocessableEntity
		}
		writeDetail(w, status, message)
		return
	}
	writeJSON(w, http.StatusAccepted, publicFromMap(s.Registry.Public(record)))
}

// verificationStatusHandler mirrors ranking_verification
// (GET /api/discovery/rankings/verification/{verification_id}).
func (s *Service) verificationStatusHandler(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("verification_id")
	public := s.Registry.Find(id)
	if public == nil {
		writeDetail(w, http.StatusNotFound, "人工验证请求不存在或已清理")
		return
	}
	writeJSON(w, http.StatusOK, publicFromMap(public))
}

// cancelVerificationHandler mirrors cancel_ranking_verification
// (DELETE /api/discovery/rankings/verification/{verification_id}).
func (s *Service) cancelVerificationHandler(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("verification_id")
	public, ok := s.Registry.Cancel(id)
	if !ok {
		writeDetail(w, http.StatusNotFound, "人工验证请求不存在或已清理")
		return
	}
	writeJSON(w, http.StatusOK, publicFromMap(public))
}

// Attach adds the challenge verification entry (discovery_api._attach_verification).
func (s *Service) Attach(chart map[string]any) map[string]any {
	return discovery.AttachVerification(chart)
}

// MaybeAutoVerify mirrors discovery_api._maybe_auto_verify: on an explicit
// refresh challenge the patient UC browser tries first; a browser failure
// keeps the ordinary challenge entry so the operator can still retry.
func (s *Service) MaybeAutoVerify(chart map[string]any) map[string]any {
	if s == nil || s.Registry == nil {
		return chart
	}
	return s.Registry.MaybeAutoVerify(discovery.AttachVerification(chart))
}

// Supersede mirrors discovery_api._supersede_verifications: a newer normal
// page wins over a waiting manual verification. Its signature matches the A4
// SupersedeVerifications hook (discovery.SupersedeVerifications(chart, s.Supersede)).
func (s *Service) Supersede(source, period string, fetched float64) {
	if s == nil || s.Registry == nil || source == "" || period == "" {
		return
	}
	s.Registry.Supersede(source, period, fetched)
}

// VerificationChartHandler is a helper for wiring tests: it runs the full
// chart decoration a challenge chart goes through (attach + optional auto
// verification on an admin refresh).
func (s *Service) VerificationChartHandler(chart map[string]any, refresh bool, admin bool) map[string]any {
	out := s.Attach(chart)
	if refresh && admin {
		out = s.MaybeAutoVerify(out)
	}
	return out
}
