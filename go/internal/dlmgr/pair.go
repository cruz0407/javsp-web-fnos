package dlmgr

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"javsp-go/internal/httpsrv"
)

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func pendingSnapshot(pending *pendingPair) *PairSnapshot {
	if pending == nil {
		return nil
	}
	proposed := pending.proposed
	return &PairSnapshot{
		Status:     "pending",
		Connected:  false,
		ExpiresAt:  pending.expiresAt.Unix(),
		ServiceURL: pending.serviceURL,
		LinkedDir:  &proposed,
		Message:    "等待光鸭管理员确认",
	}
}

func snapshotFromConfig(cfg Config) *PairSnapshot {
	if !cfg.connected() {
		return nil
	}
	return &PairSnapshot{
		Status:     "approved",
		Connected:  true,
		ServiceURL: cfg.ServiceURL,
		LinkedDir:  cfg.linkedDir(),
		ClientID:   cfg.ClientID,
		ClientName: cfg.ClientName,
	}
}

func snapshotFromPublicBase(base PublicSettings) *PairSnapshot {
	if !base.Connected {
		return nil
	}
	return &PairSnapshot{
		Status:     "approved",
		Connected:  true,
		ServiceURL: base.ServiceURL,
		LinkedDir:  base.LinkedDir,
		ClientID:   base.ClientID,
		ClientName: base.ClientName,
	}
}

// decoratePublic attaches the current pairing state and, while disconnected,
// the derived read-only linked directory suggestion so the UI can show the
// existing scrape location without any manual directory fields.
func (s *Service) decoratePublic(base PublicSettings) PublicSettings {
	if base.LinkedDir == nil {
		if derived, err := s.deps.LinkedDirResolver(); err == nil {
			local := derived
			base.LinkedDir = &local
		}
	}
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	if base.Connected {
		base.Pair = snapshotFromPublicBase(base)
		return base
	}
	if s.pending != nil {
		base.Pair = pendingSnapshot(s.pending)
		if base.LinkedDir == nil && base.Pair != nil {
			base.LinkedDir = base.Pair.LinkedDir
		}
		return base
	}
	if s.lastPair != nil {
		snap := *s.lastPair
		if snap.LinkedDir == nil {
			snap.LinkedDir = base.LinkedDir
		}
		base.Pair = &snap
		return base
	}
	base.Pair = &PairSnapshot{Status: "disconnected", ServiceURL: base.ServiceURL, LinkedDir: base.LinkedDir}
	return base
}

func pairErrToHTTP(err error) *httpsrv.HTTPError {
	svcErr := asServiceError(err)
	if isIntegrationDisabled(svcErr.Status, svcErr.Code, svcErr.Message) {
		return httpsrv.ErrHTTP(http.StatusBadRequest, integrationDisabledMessage)
	}
	switch svcErr.Status {
	case 0:
		return httpsrv.ErrHTTP(http.StatusBadGateway, "无法连接光鸭服务，请检查服务地址")
	case http.StatusTooManyRequests:
		return httpsrv.ErrHTTP(http.StatusTooManyRequests, "光鸭配对请求过于频繁，请稍后重试")
	case http.StatusUnauthorized, http.StatusForbidden:
		return httpsrv.ErrHTTP(http.StatusBadRequest, "光鸭服务拒绝配对请求: "+svcErr.Message)
	}
	if svcErr.Status >= 400 && svcErr.Status < 500 {
		return httpsrv.ErrHTTP(http.StatusBadRequest, "光鸭配对请求被拒绝: "+svcErr.Message)
	}
	return httpsrv.ErrHTTP(http.StatusBadGateway, "光鸭服务错误: "+svcErr.Message)
}

// StartPair validates the service address, derives the single linked directory
// from the existing fnOS scrape root/path map and starts a pairing request.
// It never stores a credential; only an approval returned on a later poll is
// persisted (atomic write, 0600).
func (s *Service) StartPair(ctx context.Context, rawServiceURL string) (PairSnapshot, *httpsrv.HTTPError) {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()

	s.mu.Lock()
	cfg := s.cfg
	s.mu.Unlock()
	if cfg.connected() {
		return PairSnapshot{}, httpsrv.ErrHTTP(http.StatusConflict, "已连接光鸭，请先断开连接")
	}
	urlCandidate := strings.TrimSpace(rawServiceURL)
	if urlCandidate == "" {
		urlCandidate = cfg.ServiceURL
	}
	serviceURL, err := validateServiceURL(urlCandidate)
	if err != nil {
		return PairSnapshot{}, httpsrv.ErrHTTP(http.StatusBadRequest, err.Error())
	}
	proposed, err := s.deps.LinkedDirResolver()
	if err != nil {
		return PairSnapshot{}, httpsrv.ErrHTTP(http.StatusBadRequest, err.Error())
	}
	proposed.ServicePath = cleanServicePath(proposed.ServicePath)
	if !isAbsServiceDir(proposed.ServicePath) {
		return PairSnapshot{}, httpsrv.ErrHTTP(http.StatusBadRequest, "联动目录的宿主机路径必须是绝对路径")
	}
	if strings.TrimSpace(proposed.LocalPath) == "" {
		return PairSnapshot{}, httpsrv.ErrHTTP(http.StatusBadRequest, "联动目录的本地路径不能为空")
	}

	pairClient := newServiceClient(Config{ServiceURL: serviceURL}, s.deps.HTTPClient)
	result, callErr := pairClient.startPair(ctx, "JavSP", httpsrv.DefaultVersion, proposed.ServicePath)
	if callErr != nil {
		return PairSnapshot{}, pairErrToHTTP(callErr)
	}
	now := s.deps.Now()
	expiresAt := result.ExpiresAt
	if expiresAt <= 0 {
		expiresAt = flexibleUnixTime(now.Add(5 * time.Minute).Unix())
	}
	pending := &pendingPair{
		serviceURL: serviceURL,
		requestID:  strings.TrimSpace(result.RequestID),
		pollToken:  strings.TrimSpace(result.PollToken),
		expiresAt:  time.Unix(int64(expiresAt), 0),
		proposed:   proposed,
	}

	s.mu.Lock()
	previous := s.cfg
	s.cfg.ServiceURL = serviceURL
	if err := s.saveConfigLocked(); err != nil {
		s.cfg = previous
		s.client = newServiceClient(previous, s.deps.HTTPClient)
		s.mu.Unlock()
		return PairSnapshot{}, httpsrv.ErrHTTP(http.StatusInternalServerError, "保存光鸭服务地址失败")
	}
	s.mu.Unlock()

	s.pending = pending
	s.lastPair = nil
	return *pendingSnapshot(pending), nil
}

// PollPair polls the approval status with the server-only poll token. On
// approval it saves client_id + credential + confirmed linked directory once
// (atomic 0600). Pending/rejected/expired never write a credential.
func (s *Service) PollPair(ctx context.Context) (PairSnapshot, *httpsrv.HTTPError) {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()

	s.mu.Lock()
	cfg := s.cfg
	s.mu.Unlock()
	if cfg.connected() {
		s.pending = nil
		return *snapshotFromConfig(cfg), nil
	}
	pending := s.pending
	if pending == nil {
		if s.lastPair != nil {
			return *s.lastPair, nil
		}
		return PairSnapshot{Status: "disconnected", ServiceURL: cfg.ServiceURL}, nil
	}
	now := s.deps.Now()
	if !now.Before(pending.expiresAt) {
		s.pending = nil
		snap := &PairSnapshot{
			Status:     "expired",
			ServiceURL: pending.serviceURL,
			LinkedDir:  linkedDirCopy(pending.proposed),
			Message:    "配对请求已过期，请重新连接光鸭",
		}
		s.lastPair = snap
		return *snap, nil
	}

	pollClient := newServiceClient(Config{ServiceURL: pending.serviceURL}, s.deps.HTTPClient)
	result, callErr := pollClient.pollPair(ctx, pending.requestID, pending.pollToken)
	if callErr != nil {
		svcErr := asServiceError(callErr)
		switch {
		case svcErr.Status == http.StatusUnauthorized || svcErr.Status == http.StatusForbidden:
			// Guangyapan returns 403 for an administrator rejection and for an
			// invalid poll token; either way this request cannot proceed.
			s.pending = nil
			msg := firstNonEmpty(svcErr.Message, "配对请求被拒绝或轮询凭据无效，请重新连接光鸭")
			snap := &PairSnapshot{Status: "rejected", ServiceURL: pending.serviceURL, LinkedDir: linkedDirCopy(pending.proposed),
				Message: msg}
			s.lastPair = snap
			return *snap, nil
		case isIntegrationDisabled(svcErr.Status, svcErr.Code, svcErr.Message):
			// Guangyapan disabled the integration switch after pairing started:
			// the poll token cannot be used while it is off, so surface the
			// actionable hint instead of a missing-route/expired message.
			s.pending = nil
			snap := &PairSnapshot{Status: "rejected", ServiceURL: pending.serviceURL, LinkedDir: linkedDirCopy(pending.proposed),
				Message: integrationDisabledMessage}
			s.lastPair = snap
			return *snap, nil
		case svcErr.Status == http.StatusNotFound || svcErr.Status == http.StatusGone:
			// 410 is returned for expired and already-consumed requests.
			s.pending = nil
			hint := strings.ToLower(svcErr.Code + " " + svcErr.Message)
			msg := firstNonEmpty(svcErr.Message, "配对请求已失效或已过期，请重新连接光鸭")
			if strings.Contains(hint, "consum") || strings.Contains(hint, "使用") {
				msg = "配对请求已被使用，请重新连接光鸭"
			}
			snap := &PairSnapshot{Status: "expired", ServiceURL: pending.serviceURL, LinkedDir: linkedDirCopy(pending.proposed),
				Message: msg}
			s.lastPair = snap
			return *snap, nil
		case svcErr.Status == 0 || svcErr.Status == http.StatusTooManyRequests || svcErr.Status >= 500:
			// Transient failure: keep the pending request and let the short
			// poll interval retry instead of discarding an admin approval.
			snap := pendingSnapshot(pending)
			snap.Message = "暂时无法读取配对状态，正在重试…"
			return *snap, nil
		default:
			s.pending = nil
			msg := firstNonEmpty(svcErr.Message, "配对请求失败，请重新连接光鸭")
			snap := &PairSnapshot{Status: "rejected", ServiceURL: pending.serviceURL, LinkedDir: linkedDirCopy(pending.proposed), Message: msg}
			s.lastPair = snap
			return *snap, nil
		}
	}

	switch strings.ToLower(strings.TrimSpace(result.Status)) {
	case "", "pending":
		if result.ExpiresAt > 0 {
			pending.expiresAt = time.Unix(int64(result.ExpiresAt), 0)
		}
		snap := pendingSnapshot(pending)
		if result.Message != "" {
			snap.Message = result.Message
		}
		return *snap, nil
	case "approved":
		clientID := strings.TrimSpace(result.ClientID)
		credential := strings.TrimSpace(result.Credential)
		if clientID == "" || credential == "" {
			s.pending = nil
			snap := &PairSnapshot{Status: "rejected", ServiceURL: pending.serviceURL, LinkedDir: linkedDirCopy(pending.proposed),
				Message: "光鸭配对响应缺少连接凭据，请重新连接光鸭"}
			s.lastPair = snap
			return *snap, nil
		}
		approvedService := firstNonEmpty(result.finalDir(), pending.proposed.ServicePath)
		approvedService = cleanServicePath(approvedService)
		localDir, mapErr := resolveApprovedLocal(approvedService, pending.proposed, s.deps.Getenv)
		if mapErr != nil {
			// The approval already minted a one-time credential on Guangyapan.
			// JavSP cannot use it (no local scrape path), so revoke the remote
			// client right away with that credential and never persist it.
			revoked := s.revokeUnmappedApproval(ctx, pending.serviceURL, clientID, credential)
			s.pending = nil
			msg := fmt.Sprintf("批准目录无法映射到 JavSP 现有刮削路径: %s；已撤销光鸭侧授权，请调整路径映射后重新连接光鸭", mapErr.Error())
			if !revoked {
				msg = fmt.Sprintf("批准目录无法映射到 JavSP 现有刮削路径: %s；本地已拒绝，但撤销光鸭侧授权失败，请管理员在光鸭设置页确认并撤销残留客户端", mapErr.Error())
			}
			snap := &PairSnapshot{Status: "rejected", ServiceURL: pending.serviceURL, LinkedDir: linkedDirCopy(pending.proposed),
				Message: msg, RemoteRevoked: &revoked}
			s.lastPair = snap
			return *snap, nil
		}
		clientName := firstNonEmpty(result.ClientName, "JavSP")
		serviceIdentity := normalizeServiceIdentity(firstNonEmpty(result.ServiceID, result.InstanceID, result.ServerID, pending.serviceURL))

		s.mu.Lock()
		previous := s.cfg
		s.cfg.ClientID = clientID
		s.cfg.ClientName = clientName
		s.cfg.Credential = credential
		s.cfg.ServiceURL = pending.serviceURL
		s.cfg.ServiceIdentity = serviceIdentity
		s.cfg.LinkedLocalDir = localDir
		s.cfg.LinkedServiceDir = approvedService
		s.cfg.Enabled = true
		if err := s.saveConfigLocked(); err != nil {
			s.cfg = previous
			s.client = newServiceClient(previous, s.deps.HTTPClient)
			s.mu.Unlock()
			s.pending = nil
			return PairSnapshot{}, httpsrv.ErrHTTP(http.StatusInternalServerError, "保存光鸭连接凭据失败")
		}
		saved := s.cfg
		s.mu.Unlock()
		s.pending = nil
		snap := *snapshotFromConfig(saved)
		s.lastPair = &snap
		return snap, nil
	case "rejected":
		s.pending = nil
		msg := firstNonEmpty(result.Message, result.Error, "光鸭管理员拒绝了连接请求")
		snap := &PairSnapshot{Status: "rejected", ServiceURL: pending.serviceURL, LinkedDir: linkedDirCopy(pending.proposed), Message: msg}
		s.lastPair = snap
		return *snap, nil
	case "expired":
		s.pending = nil
		msg := firstNonEmpty(result.Message, result.Error, "配对请求已过期，请重新连接光鸭")
		snap := &PairSnapshot{Status: "expired", ServiceURL: pending.serviceURL, LinkedDir: linkedDirCopy(pending.proposed), Message: msg}
		s.lastPair = snap
		return *snap, nil
	case "consumed":
		s.pending = nil
		snap := &PairSnapshot{Status: "expired", ServiceURL: pending.serviceURL, LinkedDir: linkedDirCopy(pending.proposed),
			Message: "配对请求已被使用，请重新连接光鸭"}
		s.lastPair = snap
		return *snap, nil
	default:
		s.pending = nil
		msg := firstNonEmpty(result.Message, result.Error, "未知的配对状态，请重新连接光鸭")
		snap := &PairSnapshot{Status: "rejected", ServiceURL: pending.serviceURL, LinkedDir: linkedDirCopy(pending.proposed), Message: msg}
		s.lastPair = snap
		return *snap, nil
	}
}

func linkedDirCopy(dir LinkedDir) *LinkedDir {
	copied := dir
	return &copied
}

// revokeUnmappedApproval revokes the just-issued client on Guangyapan when an
// approved directory cannot be mapped locally. It uses an ephemeral client so
// the one-time credential stays in memory, never enters the config, and never
// appears in logs. The returned flag reports whether the remote side is clean:
// a 401/403/410 means the credential is already unusable there.
func (s *Service) revokeUnmappedApproval(ctx context.Context, serviceURL, clientID, credential string) bool {
	ephemeral := newServiceClient(Config{ServiceURL: serviceURL, Credential: credential}, s.deps.HTTPClient)
	if err := ephemeral.revokeClient(ctx, clientID); err != nil {
		svcErr := asServiceError(err)
		switch svcErr.Status {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusGone:
			return true
		}
		// Deliberately log only the classified status: no credential, no token,
		// no directory path.
		log.Printf("dlmgr: self-revoke after rejected unmapped approval failed (status=%d)", svcErr.Status)
		return false
	}
	return true
}

// CancelPair drops a waiting pairing request locally. Guangyapan pending
// requests expire on their own; no credential was ever stored locally.
func (s *Service) CancelPair() PairSnapshot {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	hadPending := s.pending != nil
	s.pending = nil
	s.mu.Lock()
	cfg := s.cfg
	s.mu.Unlock()
	if cfg.connected() {
		return *snapshotFromConfig(cfg)
	}
	message := ""
	if hadPending {
		message = "已取消等待光鸭确认"
	}
	snap := &PairSnapshot{Status: "disconnected", ServiceURL: cfg.ServiceURL, Message: message}
	s.lastPair = snap
	return *snap
}

// Disconnect revokes the paired client on Guangyapan and clears local
// credentials/linked directory while keeping historical jobs. When Guangyapan
// is unreachable the local side still disconnects and reports that the remote
// client may need manual cleanup.
func (s *Service) Disconnect(ctx context.Context) (PairSnapshot, *httpsrv.HTTPError) {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()

	s.mu.Lock()
	cfg := s.cfg
	s.mu.Unlock()
	s.pending = nil
	remoteRevoked := true
	warning := ""
	if cfg.connected() {
		revokeClient := newServiceClient(cfg, s.deps.HTTPClient)
		if err := revokeClient.revokeClient(ctx, cfg.ClientID); err != nil {
			svcErr := asServiceError(err)
			switch svcErr.Status {
			case http.StatusUnauthorized, http.StatusForbidden, http.StatusGone:
				// Credential is already unusable, so the remote side is clean.
				remoteRevoked = true
			default:
				remoteRevoked = false
				warning = "光鸭服务暂时不可达，本地已断开；远端授权可能仍需在光鸭页面清理"
			}
		}
	}

	s.mu.Lock()
	previous := s.cfg
	s.cfg.Credential = ""
	s.cfg.ClientID = ""
	s.cfg.ClientName = ""
	s.cfg.LinkedLocalDir = ""
	s.cfg.LinkedServiceDir = ""
	s.cfg.Enabled = false
	if err := s.saveConfigLocked(); err != nil {
		s.cfg = previous
		s.client = newServiceClient(previous, s.deps.HTTPClient)
		s.mu.Unlock()
		return PairSnapshot{}, httpsrv.ErrHTTP(http.StatusInternalServerError, "清除本地光鸭连接失败")
	}
	serviceURL := s.cfg.ServiceURL
	s.mu.Unlock()

	snap := &PairSnapshot{
		Status:        "disconnected",
		Connected:     false,
		ServiceURL:    serviceURL,
		Message:       warning,
		RemoteRevoked: &remoteRevoked,
	}
	s.lastPair = snap
	return *snap, nil
}
