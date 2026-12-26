package dlmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const maxServiceResponseBytes = 8 << 20

// integrationDisabledMessage is the single actionable hint for Guangyapan's
// explicit "integration API disabled" response (HTTP 404 + code=disabled). It
// stays distinct from an ordinary 404 (wrong address / older service without
// the integration routes), which keeps the "未找到联动接口" meaning.
const integrationDisabledMessage = "光鸭设置页「联动授权」未启用，请在光鸭设置页打开“启用联动接口”开关后重试"

// isIntegrationDisabled identifies Guangyapan's explicit disabled-integration
// 404. Only that exact response (code=disabled or the known disabled text) is
// classified as disabled; any other 404 remains an ordinary missing route.
func isIntegrationDisabled(status int, code, message string) bool {
	if status != http.StatusNotFound {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(code), "disabled") {
		return true
	}
	hint := strings.ToLower(strings.TrimSpace(message))
	return strings.Contains(hint, "联动接口未启用") ||
		strings.Contains(hint, "联动授权未启用") ||
		strings.Contains(hint, "integration disabled")
}

// probeDisabled inspects the raw probe response map (never containing any
// credential) for the same disabled signature.
func probeDisabled(status int, health map[string]any) bool {
	if status != http.StatusNotFound || health == nil {
		return false
	}
	code, _ := health["code"].(string)
	message := ""
	for _, key := range []string{"error", "message", "detail"} {
		if text, ok := health[key].(string); ok && strings.TrimSpace(text) != "" {
			message = text
			break
		}
	}
	return isIntegrationDisabled(status, code, message)
}

// ServiceError is a classified error from the Guangyapan integration API.
type ServiceError struct {
	Status  int
	Code    string
	Message string
}

func (e *ServiceError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("光鸭服务返回 %d", e.Status)
	}
	return e.Message
}

// flexibleUnixTime accepts a Unix seconds number or an RFC3339 timestamp for
// pair expiry fields.
type flexibleUnixTime int64

func (t *flexibleUnixTime) UnmarshalJSON(data []byte) error {
	trimmed := strings.Trim(strings.TrimSpace(string(data)), `"`)
	if trimmed == "" || trimmed == "null" {
		*t = 0
		return nil
	}
	if numeric, err := strconv.ParseFloat(trimmed, 64); err == nil {
		*t = flexibleUnixTime(int64(numeric))
		return nil
	}
	if parsed, err := time.Parse(time.RFC3339, trimmed); err == nil {
		*t = flexibleUnixTime(parsed.Unix())
		return nil
	}
	return fmt.Errorf("invalid timestamp")
}

// dirValue accepts either a string or a small object carrying the final
// approved directory under common aliases.
type dirValue string

func (d *dirValue) UnmarshalJSON(data []byte) error {
	var text string
	if json.Unmarshal(data, &text) == nil {
		*d = dirValue(strings.TrimSpace(text))
		return nil
	}
	var obj struct {
		ServicePath string `json:"service_path"`
		HostPath    string `json:"host_path"`
		Path        string `json:"path"`
		Dir         string `json:"dir"`
	}
	if json.Unmarshal(data, &obj) == nil {
		for _, value := range []string{obj.ServicePath, obj.HostPath, obj.Path, obj.Dir} {
			if strings.TrimSpace(value) != "" {
				*d = dirValue(strings.TrimSpace(value))
				return nil
			}
		}
	}
	*d = ""
	return nil
}

// serviceClient talks to the external download service. The pairing credential
// is only placed in the X-Integration-Token header and never logged.
type serviceClient struct {
	baseURL    string
	credential string
	http       *http.Client
}

func newServiceClient(cfg Config, httpClient *http.Client) *serviceClient {
	base := strings.TrimRight(strings.TrimSpace(cfg.ServiceURL), "/")
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 20 * time.Second}
	}
	return &serviceClient{baseURL: base, credential: strings.TrimSpace(cfg.Credential), http: httpClient}
}

func (c *serviceClient) do(ctx context.Context, method, apiPath string, body any, out any) error {
	return c.doWithHeaders(ctx, method, apiPath, body, nil, out)
}

func (c *serviceClient) doWithHeaders(ctx context.Context, method, apiPath string, body any, headers map[string]string, out any) error {
	if c.baseURL == "" {
		return &ServiceError{Status: 0, Code: "not_configured", Message: "未配置光鸭服务地址"}
	}
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+apiPath, reader)
	if err != nil {
		return &ServiceError{Status: 0, Code: "bad_url", Message: "光鸭服务地址无效"}
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.credential != "" {
		req.Header.Set("X-Integration-Token", c.credential)
	}
	for key, value := range headers {
		if strings.TrimSpace(value) != "" {
			req.Header.Set(key, value)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return &ServiceError{Status: 0, Code: "unreachable", Message: "无法连接光鸭下载服务"}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxServiceResponseBytes))
	if err != nil {
		return &ServiceError{Status: resp.StatusCode, Code: "read_error", Message: "读取光鸭服务响应失败"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var envelope serviceEnvelope
		_ = json.Unmarshal(raw, &envelope)
		message := strings.TrimSpace(envelope.Error)
		if message == "" {
			message = fmt.Sprintf("光鸭服务返回 %d", resp.StatusCode)
		}
		return &ServiceError{Status: resp.StatusCode, Code: envelope.Code, Message: message}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return &ServiceError{Status: resp.StatusCode, Code: "bad_response", Message: "光鸭服务响应格式无效"}
	}
	return nil
}

func (c *serviceClient) health(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	if err := c.do(ctx, http.MethodGet, "/api/integration/health", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// probe checks whether the configured address answers the integration health
// route at all, without sending any credential. Used before a connection is
// established so the browser can validate the address only.
func (c *serviceClient) probe(ctx context.Context) (int, map[string]any, error) {
	if c.baseURL == "" {
		return 0, nil, &ServiceError{Status: 0, Code: "not_configured", Message: "未配置光鸭服务地址"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/integration/health", nil)
	if err != nil {
		return 0, nil, &ServiceError{Status: 0, Code: "bad_url", Message: "光鸭服务地址无效"}
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, &ServiceError{Status: 0, Code: "unreachable", Message: "无法连接光鸭下载服务"}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxServiceResponseBytes))
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out, nil
}

type pairStartResult struct {
	RequestID string           `json:"request_id"`
	PollToken string           `json:"poll_token"`
	ExpiresAt flexibleUnixTime `json:"expires_at"`
	Status    string           `json:"status"`
}

func (c *serviceClient) startPair(ctx context.Context, clientName, clientVersion, proposedDir string) (pairStartResult, error) {
	body := map[string]any{
		"client_name":    clientName,
		"client_version": clientVersion,
	}
	if strings.TrimSpace(proposedDir) != "" {
		body["proposed_dir"] = proposedDir
	}
	var envelope struct {
		pairStartResult
		Request *pairStartResult `json:"request"`
	}
	if err := c.do(ctx, http.MethodPost, "/api/integration/pair/requests", body, &envelope); err != nil {
		return pairStartResult{}, err
	}
	out := envelope.pairStartResult
	if out.RequestID == "" && envelope.Request != nil {
		out = *envelope.Request
	}
	if strings.TrimSpace(out.RequestID) == "" {
		return pairStartResult{}, &ServiceError{Status: 502, Code: "bad_response", Message: "光鸭配对接口未返回请求ID"}
	}
	if strings.TrimSpace(out.PollToken) == "" {
		return pairStartResult{}, &ServiceError{Status: 502, Code: "bad_response", Message: "光鸭配对接口未返回轮询凭据"}
	}
	return out, nil
}

type pairPollResult struct {
	Status      string           `json:"status"`
	ServiceID   string           `json:"service_id"`
	InstanceID  string           `json:"instance_id"`
	ServerID    string           `json:"server_id"`
	ClientID    string           `json:"client_id"`
	ClientName  string           `json:"client_name"`
	Credential  string           `json:"credential"`
	ApprovedDir dirValue         `json:"approved_dir"`
	TargetDir   dirValue         `json:"target_dir"`
	ServiceDir  dirValue         `json:"service_dir"`
	LinkedDir   dirValue         `json:"linked_dir"`
	Dir         dirValue         `json:"dir"`
	Message     string           `json:"message"`
	Error       string           `json:"error"`
	Code        string           `json:"code"`
	ExpiresAt   flexibleUnixTime `json:"expires_at"`
}

func (p pairPollResult) finalDir() string {
	for _, candidate := range []dirValue{p.ApprovedDir, p.TargetDir, p.ServiceDir, p.LinkedDir, p.Dir} {
		if strings.TrimSpace(string(candidate)) != "" {
			return strings.TrimSpace(string(candidate))
		}
	}
	return ""
}

type pairClientFields struct {
	ClientID   string `json:"client_id"`
	ClientName string `json:"client_name"`
	Credential string `json:"credential"`
}

func (c *serviceClient) pollPair(ctx context.Context, requestID, pollToken string) (pairPollResult, error) {
	apiPath := "/api/integration/pair/requests/" + url.PathEscape(requestID)
	var envelope struct {
		pairPollResult
		Request *pairPollResult   `json:"request"`
		Client  *pairClientFields `json:"client"`
		Data    *pairPollResult   `json:"data"`
	}
	headers := map[string]string{"X-Pair-Token": pollToken}
	if err := c.doWithHeaders(ctx, http.MethodGet, apiPath, nil, headers, &envelope); err != nil {
		return pairPollResult{}, err
	}
	out := envelope.pairPollResult
	if out.Status == "" && envelope.Request != nil {
		out = *envelope.Request
	}
	if out.Status == "" && envelope.Data != nil {
		out = *envelope.Data
	}
	if envelope.Client != nil {
		if out.ClientID == "" {
			out.ClientID = envelope.Client.ClientID
		}
		if out.ClientName == "" {
			out.ClientName = envelope.Client.ClientName
		}
		if out.Credential == "" {
			out.Credential = envelope.Client.Credential
		}
	}
	return out, nil
}

// revokeClient uses Guangyapan's self-revoke endpoint with the paired
// credential (POST /api/integration/clients/self/revoke, or
// DELETE /api/integration/clients/self). Legacy per-client revoke routes are
// tried only as fallbacks; callers still clear local credentials if every
// attempt fails.
func (c *serviceClient) revokeClient(ctx context.Context, clientID string) error {
	type revokeAttempt struct {
		method string
		path   string
		body   any
	}
	apiPath := "/api/integration/clients/" + url.PathEscape(clientID)
	attempts := []revokeAttempt{
		{http.MethodPost, "/api/integration/clients/self/revoke", map[string]any{}},
		{http.MethodDelete, "/api/integration/clients/self", nil},
		{http.MethodDelete, apiPath, nil},
		{http.MethodPost, apiPath + "/revoke", map[string]any{}},
	}
	var lastErr error
	for _, attempt := range attempts {
		err := c.do(ctx, attempt.method, attempt.path, attempt.body, nil)
		if err == nil {
			return nil
		}
		lastErr = err
		svcErr := asServiceError(err)
		if svcErr.Status != http.StatusNotFound && svcErr.Status != http.StatusMethodNotAllowed {
			return err
		}
	}
	if lastErr == nil {
		return &ServiceError{Status: 0, Code: "revoke_failed", Message: "光鸭自助吊销失败"}
	}
	return lastErr
}

// resolve calls Guangyapan's task-resolve endpoint used by the cloud-add
// popup. It never writes anything locally. Older Guangyapan versions without
// this route answer 404 code=not_found, which callers classify as unsupported.
func (c *serviceClient) resolve(ctx context.Context, magnet string) (ResolveResult, error) {
	body := map[string]string{"url": magnet}
	var out ResolveResult
	if err := c.do(ctx, http.MethodPost, "/api/integration/resolve", body, &out); err != nil {
		return ResolveResult{}, err
	}
	if !out.Success {
		message := strings.TrimSpace(out.Error)
		if message == "" {
			message = "光鸭解析任务失败"
		}
		return ResolveResult{}, &ServiceError{Status: http.StatusBadGateway, Code: "bad_response", Message: message}
	}
	if out.Files == nil {
		out.Files = []ResolveFile{}
	}
	return out, nil
}

// isResolveUnsupported identifies an older Guangyapan that lacks the
// integration resolve route (ordinary 404 code=not_found). The explicit
// disabled-integration 404 stays distinct and is never treated as fallback.
func isResolveUnsupported(err error) bool {
	svcErr := asServiceError(err)
	if svcErr.Status != http.StatusNotFound || isIntegrationDisabled(svcErr.Status, svcErr.Code, svcErr.Message) {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(svcErr.Code), "not_found")
}

func (c *serviceClient) createJob(ctx context.Context, body map[string]any) (ServiceJob, bool, error) {
	var out serviceEnvelope
	if err := c.do(ctx, http.MethodPost, "/api/integration/jobs", body, &out); err != nil {
		return ServiceJob{}, false, err
	}
	if strings.TrimSpace(out.Job.JobID) == "" {
		return ServiceJob{}, false, &ServiceError{Status: 502, Code: "bad_response", Message: "光鸭服务未返回作业ID"}
	}
	return out.Job, out.Deduplicated, nil
}

func (c *serviceClient) getJob(ctx context.Context, jobID string) (ServiceJob, error) {
	var out serviceEnvelope
	path := "/api/integration/jobs/" + url.PathEscape(jobID)
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return ServiceJob{}, err
	}
	if strings.TrimSpace(out.Job.JobID) == "" {
		return ServiceJob{}, &ServiceError{Status: 502, Code: "bad_response", Message: "光鸭服务未返回作业详情"}
	}
	return out.Job, nil
}

func (c *serviceClient) retryJob(ctx context.Context, jobID string) (ServiceJob, error) {
	var out serviceEnvelope
	path := "/api/integration/jobs/" + url.PathEscape(jobID) + "/retry"
	if err := c.do(ctx, http.MethodPost, path, map[string]any{}, &out); err != nil {
		return ServiceJob{}, err
	}
	return out.Job, nil
}

func (c *serviceClient) cancelJob(ctx context.Context, jobID string) (ServiceJob, error) {
	var out serviceEnvelope
	path := "/api/integration/jobs/" + url.PathEscape(jobID) + "/cancel"
	if err := c.do(ctx, http.MethodPost, path, map[string]any{}, &out); err != nil {
		return ServiceJob{}, err
	}
	return out.Job, nil
}

func asServiceError(err error) *ServiceError {
	var svcErr *ServiceError
	if errors.As(err, &svcErr) {
		return svcErr
	}
	return &ServiceError{Status: 0, Code: "internal", Message: err.Error()}
}
