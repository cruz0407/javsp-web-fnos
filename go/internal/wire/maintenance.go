package wire

import (
	"net"
	"net/http"
)

// Keep the original authentication on all allowed endpoints. Only the
// container-local smoke probe can reach them; do not trust forwarded headers.
func maintenanceHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Javsp-Maintenance", "1")
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err == nil && net.ParseIP(host).IsLoopback() {
			switch r.Method + " " + r.URL.Path {
			case "GET /health", "POST /api/auth/login", "GET /api/presets", "GET /api/tasks", "GET /api/library/collection/rules", "POST /api/ffmpeg/verify":
				next.ServeHTTP(w, r)
				return
			}
		}
		http.Error(w, "upgrade maintenance", http.StatusServiceUnavailable)
	})
}
