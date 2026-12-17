package sites

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"javsp-go/internal/provider"
)

// errorSemantics mirrors testdata/error_semantics.json recorded from vendor
// Python (record_error_semantics.py). Messages are health vocabulary only.
type errorSemantics struct {
	Exc     string `json:"exc"`
	Message string `json:"message"`
	Health  string `json:"health"`
}

func loadErrorSemantics(t *testing.T) map[string]map[string]errorSemantics {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "error_semantics.json"))
	if err != nil {
		t.Fatalf("read error_semantics.json: %v", err)
	}
	var out map[string]map[string]errorSemantics
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("parse error_semantics.json: %v", err)
	}
	return out
}

var errorTestDVDID = map[string]string{
	"jav321fix": "IPX-177", "airavfix": "IPX-177", "avsox": "082713-417",
	"fc2ppvdb": "FC2-4497837", "njav": "012023_002", "avwiki": "SSIS-698",
	"dl_getchu": "GETCHU-4049233", "gyutto": "GYUTTO-266923", "arzon": "SONE-273",
	"arzon_iv": "SHMO-031", "fc2fan": "FC2-1879420", "javmenu": "IPX-177", "mgstage": "IPX-177",
}

// scenarioBody maps a scenario name to the fake HTTP status/body the vendor
// recording used (kept identical so Go and Python see the same input).
func scenarioBody(name string) (int, []byte, string) {
	cf := []byte("<html><head><title>Just a moment...</title></head><body>Enable JavaScript and cookies to continue</body></html>")
	login := []byte("<html><body><form action='/login'><input type='password' name='pw'></form></body></html>")
	structure := []byte("<html><head><title>ok</title></head><body><div>nothing relevant here</div></body></html>")
	switch name {
	case "http_404":
		return 404, []byte("<html>nf</html>"), "text/html"
	case "http_403":
		return 403, []byte("<html>fb</html>"), "text/html"
	case "http_429":
		return 429, []byte("<html>rl</html>"), "text/html"
	case "http_500":
		return 500, []byte("<html>se</html>"), "text/html"
	case "challenge_403":
		return 403, cf, "text/html"
	case "challenge_200":
		return 200, cf, "text/html"
	case "empty_200":
		return 200, []byte(""), "text/html"
	case "structure_200":
		return 200, structure, "text/html"
	case "login_200":
		return 200, login, "text/html"
	case "no_results_200":
		return 200, []byte("<html><body><h2>no link</h2></body></html>"), "text/html"
	case "redirect_home":
		return 200, []byte("<html>home</html>"), "text/html"
	}
	return 200, structure, "text/html"
}

// TestErrorSemanticsParity asserts each site's Go error health_status matches the
// vendor Python classify_exception result for the same fake response (offline).
func TestErrorSemanticsParity(t *testing.T) {
	semantics := loadErrorSemantics(t)
	for site, scenarios := range semantics {
		site := site
		dvdid := errorTestDVDID[site]
		for name, want := range scenarios {
			name, want := name, want
			t.Run(site+"/"+name, func(t *testing.T) {
				status, body, ct := scenarioBody(name)
				handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					// arzon age-check cookie endpoint always succeeds.
					if (site == "arzon" || site == "arzon_iv") && r.URL.Path == "/index.php" {
						w.Header().Add("Set-Cookie", "adc=1; Path=/")
						w.WriteHeader(200)
						_, _ = w.Write([]byte("<html></html>"))
						return
					}
					if name == "redirect_home" {
						if r.URL.Path != "/" {
							http.Redirect(w, r, "/", http.StatusFound)
							return
						}
					}
					w.Header().Set("Content-Type", ct)
					w.WriteHeader(status)
					_, _ = w.Write(body)
				})
				srv := newTestServer(t, handler)
				deps := replayDeps(t, srv, defaultReplayConfig())
				_, err := runReplay(t, site, dvdid, deps)
				if want.Exc == "" {
					if err != nil {
						t.Fatalf("%s %s: expected success, got %v", site, name, err)
					}
					return
				}
				if err == nil {
					t.Fatalf("%s %s: expected error health=%s, got success", site, name, want.Health)
				}
				ce := provider.AsCrawlError(site, err)
				gotHealth := ce.HealthStatus()
				if gotHealth != want.Health {
					t.Errorf("%s %s: health got=%q want=%q (python exc=%s, kind=%s, reason=%s)",
						site, name, gotHealth, want.Health, want.Exc, ce.Kind, ce.Reason)
				}
			})
		}
	}
}

// newTestServer is a small helper shared by error/special tests.
func newTestServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}