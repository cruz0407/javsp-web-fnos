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
	"strings"
	"time"
)

const maxServiceResponseBytes = 8 << 20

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

// serviceClient talks to the external download service. The token is only
// placed in the X-Integration-Token header and never logged.
type serviceClient struct {
	baseURL string
	token   string
	http    *http.Client
}

func newServiceClient(cfg Config, httpClient *http.Client) *serviceClient {
	base := strings.TrimRight(strings.TrimSpace(cfg.ServiceURL), "/")
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 20 * time.Second}
	}
	return &serviceClient{baseURL: base, token: strings.TrimSpace(cfg.Token), http: httpClient}
}

func (c *serviceClient) do(ctx context.Context, method, apiPath string, body any, out any) error {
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
	if c.token != "" {
		req.Header.Set("X-Integration-Token", c.token)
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
