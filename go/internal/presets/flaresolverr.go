package presets

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/sidecar"
)

// browserServiceTest mirrors flaresolverr_api.test_browser_service:
// flaresolverr.health(flaresolverr.service_url(url)).
func (s *Service) browserServiceTest(url string) (*pyjson.OrderedMap, *apiError) {
	if len([]rune(url)) > 2048 {
		return nil, fail(422, "请求参数无效：url")
	}
	endpoint, err := sidecar.FlareSolverrServiceURL(url)
	if err != nil {
		return nil, fail(400, err.Error())
	}
	client := s.deps.FlareSolverrClient
	if client == nil {
		client = &http.Client{
			Timeout: 5 * time.Second,
			// flaresolverr._service_call uses trust_env=False and no redirects.
			Transport: &http.Transport{Proxy: nil},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	healthURL := strings.TrimSuffix(endpoint, "/v1") + "/"
	request, reqErr := http.NewRequest(http.MethodGet, healthURL, nil)
	if reqErr != nil {
		return nil, fail(400, "FlareSolverr 连接失败、超时或响应无效；请检查配套容器、地址与 Docker 网络")
	}
	response, doErr := client.Do(request)
	if doErr != nil {
		return nil, fail(400, "FlareSolverr 连接失败、超时或响应无效；请检查配套容器、地址与 Docker 网络")
	}
	body, readErr := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	_ = response.Body.Close()
	if readErr != nil {
		return nil, fail(400, "FlareSolverr 连接失败、超时或响应无效；请检查配套容器、地址与 Docker 网络")
	}
	if response.StatusCode != http.StatusOK {
		// flaresolverr._service_error never echoes cookies or target URLs.
		return nil, fail(400, "FlareSolverr 服务 HTTP "+itoa(response.StatusCode)+"，请检查地址和容器状态")
	}
	data := map[string]any{}
	if err := json.Unmarshal(body, &data); err != nil || len(data) == 0 {
		// Non-JSON or a non-object payload maps onto the same connection text.
		return nil, fail(400, "FlareSolverr 连接失败、超时或响应无效；请检查配套容器、地址与 Docker 网络")
	}
	version, versionIsText := data["version"].(string)
	if message, _ := data["msg"].(string); message != "FlareSolverr is ready!" || !versionIsText {
		return nil, fail(400, "目标服务未返回 FlareSolverr 就绪状态，请检查服务地址")
	}
	runes := []rune(version)
	if len(runes) > 80 {
		version = string(runes[:80])
	}
	return pyjson.NewOrderedMap().Set("ok", true).Set("version", version), nil
}

func itoa(value int) string {
	return pyjson.DumpString(value)
}
