package artwork

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"javsp-go/internal/httpsrv"
)

// apiError carries the FastAPI HTTPException status/detail shape.
type apiError struct {
	status int
	detail string
}

func (e *apiError) Error() string { return e.detail }

func fail(status int, detail string) *apiError { return &apiError{status: status, detail: detail} }

// writeAPIError writes {"detail": "..."} with the status code.
func writeAPIError(w http.ResponseWriter, err error) {
	var apiErr *apiError
	if e, ok := err.(*apiError); ok {
		apiErr = e
	} else {
		apiErr = fail(http.StatusBadRequest, err.Error())
	}
	httpsrv.WriteJSON(w, apiErr.status, httpsrv.NewOrderedMap().Set("detail", apiErr.detail))
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	httpsrv.WriteJSON(w, status, payload)
}

func writeOrdered(w http.ResponseWriter, status int, payload *httpsrv.OrderedMap) {
	httpsrv.WriteJSON(w, status, payload)
}

func writeBytes(w http.ResponseWriter, status int, contentType string, content []byte, headers map[string]string) {
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	for key, value := range headers {
		w.Header().Set(key, value)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(content)))
	w.WriteHeader(status)
	_, _ = w.Write(content)
}

// readJSONBody decodes an optional JSON object body into a map.
func readJSONBody(r *http.Request, required bool) (map[string]any, error) {
	if r.Body == nil {
		if required {
			return nil, fail(http.StatusUnprocessableEntity, "请求体不能为空")
		}
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	var raw any
	if err := dec.Decode(&raw); err != nil {
		if err.Error() == "EOF" {
			if required {
				return nil, fail(http.StatusUnprocessableEntity, "请求体不能为空")
			}
			return map[string]any{}, nil
		}
		return nil, fail(http.StatusUnprocessableEntity, "请求体不是有效的 JSON")
	}
	m := asMap(raw)
	if m == nil {
		return nil, fail(http.StatusUnprocessableEntity, "请求体必须是 JSON 对象")
	}
	return m, nil
}

// queryTruthy mirrors FastAPI's bool query parameter parsing.
func queryTruthy(r *http.Request, name string, def bool) (bool, error) {
	raw, present := r.URL.Query()[name]
	if !present || len(raw) == 0 || strings.TrimSpace(raw[0]) == "" {
		return def, nil
	}
	switch strings.ToLower(strings.TrimSpace(raw[0])) {
	case "true", "1", "on", "yes", "y", "t":
		return true, nil
	case "false", "0", "off", "no", "n", "f":
		return false, nil
	}
	return false, fail(http.StatusUnprocessableEntity, "请求参数无效："+name)
}

func queryLiteral(r *http.Request, name, def string, allowed map[string]bool) (string, error) {
	raw, present := r.URL.Query()[name]
	if !present || len(raw) == 0 || raw[0] == "" {
		return def, nil
	}
	value := raw[0]
	if !allowed[value] {
		return "", fail(http.StatusUnprocessableEntity, "请求参数无效："+name)
	}
	return value, nil
}

func queryIntOptional(r *http.Request, name string) (*int, error) {
	raw, present := r.URL.Query()[name]
	if !present || len(raw) == 0 || raw[0] == "" {
		return nil, nil
	}
	value, err := strconv.Atoi(raw[0])
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, "请求参数无效："+name)
	}
	return &value, nil
}

func queryString(r *http.Request, name string) string { return r.URL.Query().Get(name) }
