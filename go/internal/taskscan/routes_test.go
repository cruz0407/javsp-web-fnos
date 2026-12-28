package taskscan

import (
	"net/http"
	"testing"

	"javsp-go/internal/httpsrv"
)

// TestRoutesMatchFrozenTable locks the B1 route list to httpsrv.Routes() so the
// coordinator's guard wiring (method+pattern lookup) cannot silently miss.
func TestRoutesMatchFrozenTable(t *testing.T) {
	type entry struct {
		method, path string
		auth         httpsrv.RouteAuth
	}
	want := []entry{
		{"POST", "/api/tasks", httpsrv.AuthUser},
		{"POST", "/api/tasks/plan", httpsrv.AuthUser},
		{"POST", "/api/tasks/retry-batch", httpsrv.AuthOperator},
		{"POST", "/api/scrape-status", httpsrv.AuthUser},
		{"GET", "/api/auto-scrape-schedules", httpsrv.AuthAdmin},
		{"POST", "/api/auto-scrape-schedules", httpsrv.AuthAdmin},
		{"PUT", "/api/auto-scrape-schedules/{schedule_id}", httpsrv.AuthAdmin},
		{"DELETE", "/api/auto-scrape-schedules/{schedule_id}", httpsrv.AuthAdmin},
		{"POST", "/api/auto-scrape-schedules/{schedule_id}/run", httpsrv.AuthAdmin},
		{"DELETE", "/api/auto-scrape-schedules/{schedule_id}/runs/{run_id}", httpsrv.AuthAdmin},
		{"GET", "/api/download-auto-scrape-runs", httpsrv.AuthAdmin},
	}
	table := map[string]httpsrv.Route{}
	for _, route := range httpsrv.Routes() {
		table[route.Method+" "+route.Path] = route
	}
	for _, item := range want {
		route, ok := table[item.method+" "+item.path]
		if !ok {
			t.Fatalf("route %s %s missing from the frozen table", item.method, item.path)
		}
		if route.Auth != item.auth {
			t.Fatalf("route %s %s auth=%s, expected %s", item.method, item.path, route.Auth, item.auth)
		}
	}
}

func TestRegisterRoutesHonoursGuard(t *testing.T) {
	var calls []string
	env := newTestEnvWith(t, func(deps *Deps) {
		deps.Guard = func(method, path string, next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls = append(calls, method+" "+path)
				http.Error(w, "guard", http.StatusUnauthorized)
			})
		}
	})
	rec := env.do(http.MethodPost, "/api/tasks", map[string]any{"input_directory": "/x"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("guarded route = %d %s", rec.Code, rec.Body.String())
	}
	if len(calls) != 1 || calls[0] != "POST /api/tasks" {
		t.Fatalf("guard calls=%v", calls)
	}
	// The guard receives the frozen pattern (not the concrete path) for
	// parameterised routes.
	env.do(http.MethodDelete, "/api/auto-scrape-schedules/abc123/runs/def456", nil)
	if len(calls) != 2 || calls[1] != "DELETE /api/auto-scrape-schedules/{schedule_id}/runs/{run_id}" {
		t.Fatalf("guard pattern calls=%v", calls)
	}
}

func TestRouteTableHasNoUnregisteredB1Stubs(t *testing.T) {
	// Guard against typos: every B1 path is handled by the outer mux (guard or
	// handler), never falls through to the 501 stub.
	env := newTestEnv(t)
	cases := []struct{ method, path string }{
		{"POST", "/api/tasks"},
		{"POST", "/api/tasks/plan"},
		{"POST", "/api/tasks/retry-batch"},
		{"POST", "/api/scrape-status"},
		{"GET", "/api/auto-scrape-schedules"},
		{"POST", "/api/auto-scrape-schedules"},
		{"PUT", "/api/auto-scrape-schedules/{schedule_id}"},
		{"DELETE", "/api/auto-scrape-schedules/{schedule_id}"},
		{"POST", "/api/auto-scrape-schedules/{schedule_id}/run"},
		{"DELETE", "/api/auto-scrape-schedules/{schedule_id}/runs/{run_id}"},
		{"GET", "/api/download-auto-scrape-runs"},
	}
	for _, item := range cases {
		concrete := item.path
		switch concrete {
		case "/api/auto-scrape-schedules/{schedule_id}":
			concrete = "/api/auto-scrape-schedules/missing123"
		case "/api/auto-scrape-schedules/{schedule_id}/run":
			concrete = "/api/auto-scrape-schedules/missing123/run"
		case "/api/auto-scrape-schedules/{schedule_id}/runs/{run_id}":
			concrete = "/api/auto-scrape-schedules/missing123/runs/run123"
		}
		rec := env.do(item.method, concrete, nil)
		if rec.Code == http.StatusNotImplemented || rec.Header().Get("X-JavSP-Stub") != "" {
			t.Fatalf("route %s %s fell through to the stub: %d", item.method, item.path, rec.Code)
		}
	}
}

func TestLegacyUpdateRoutesAbsent(t *testing.T) {
	env := newTestEnv(t)
	for _, item := range []struct{ method, path string }{
		{"GET", "/api/update"},
		{"POST", "/api/update/check"},
		{"POST", "/api/update/apply"},
		{"PUT", "/api/update/settings"},
	} {
		req, err := http.NewRequest(item.method, item.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, pattern := env.mux.Handler(req); pattern != "" {
			t.Errorf("legacy handler registered: %s", pattern)
		}
		for _, route := range httpsrv.Routes() {
			if route.Path == item.path {
				t.Errorf("legacy route retained: %s", route.Path)
			}
		}
	}
}
