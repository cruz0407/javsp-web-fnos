package httpsrv

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// newAvailabilityTTLServer builds the stat fixture with the production-style
// availability TTL and a controllable clock. Legacy library_cache_test.go runs
// with the TTL disabled through TestMain; these tests pin the 259 M-4
// contract: one availability pass is shared across overview pages,
// overview-groups and the limit=1 metrics probe for the TTL window.
func newAvailabilityTTLServer(t *testing.T, ttl time.Duration) (*Server, *statSources, string, *time.Time) {
	t.Helper()
	srv, src, root := newStatFixtureServer(t)
	now := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	srv.lib.availabilityTTL = ttl
	srv.lib.availabilityNow = func() time.Time { return now }
	return srv, src, root, &now
}

// warmAvailabilityEntry runs the cold build (localCatalog availability pass)
// and one follow-up request that populates the TTL cache.
func warmAvailabilityEntry(t *testing.T, srv *Server, libs []Library) {
	t.Helper()
	srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
}

func overviewTotal(t *testing.T, payload []byte) int {
	t.Helper()
	total, ok := toFloat(mustGet(mustParse(t, payload), "total"))
	if !ok {
		t.Fatalf("overview payload has no numeric total: %s", payload)
	}
	return int(total)
}

func TestAvailabilityTTLReusesAcrossOverviewProbesAndGroups(t *testing.T) {
	srv, src, _, now := newAvailabilityTTLServer(t, 30*time.Second)
	libs := src.libs
	warmAvailabilityEntry(t, srv, libs)

	// The TTL cache must be primed by the warm-up; record the exact payload
	// bytes so every page / probe / group response inside the window is
	// byte-identical to the baseline request.
	baselineEtag, baselinePayload := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	_, baselineProbe := srv.lib.OverviewPageJSON(1, 0, libs, OverviewOptions{})
	_, baselineGroups := srv.lib.OverviewGroupsJSON("actress", 0, 24, "", libs, "existing", "", "admin:admin")
	srv.lib.ResetLibraryCacheStats()
	src.resetProbes()

	for i := 0; i < 5; i++ {
		etag, payload := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
		if etag != baselineEtag || string(payload) != string(baselinePayload) {
			t.Fatalf("overview page changed inside the availability TTL")
		}
		probeEtag, probePayload := srv.lib.OverviewPageJSON(1, 0, libs, OverviewOptions{})
		if probeEtag != "" && string(probePayload) == "" {
			t.Fatal("empty limit=1 probe payload")
		}
		if string(probePayload) != string(baselineProbe) {
			t.Fatalf("limit=1 probe payload changed inside the availability TTL")
		}
		groupsEtag, groupsPayload := srv.lib.OverviewGroupsJSON("actress", 0, 24, "", libs, "existing", "", "admin:admin")
		if groupsEtag != "" && string(groupsPayload) != string(baselineGroups) {
			t.Fatalf("overview-groups payload changed inside the availability TTL")
		}
		if i == 0 {
			// A second grouping (year) must share the same availability result.
			srv.lib.OverviewGroupsJSON("year", 0, 24, "", libs, "existing", "", "admin:admin")
		}
	}
	if calls, dirs := atomic.LoadInt64(&src.statCalls), atomic.LoadInt64(&src.infoCalls); calls != 0 || dirs != 0 {
		t.Fatalf("requests inside the availability TTL still probed the filesystem: %d path stat, %d dir stat", calls, dirs)
	}
	stats := srv.lib.LibraryCacheStats()
	if stats["check_ttl_reuse"] == 0 {
		t.Fatalf("expected check_ttl_reuse > 0, got %v", stats)
	}

	// After the TTL the availability pass runs again; when nothing changed the
	// payload/etag stay identical.
	*now = now.Add(31 * time.Second)
	src.resetProbes()
	etagAfter, payloadAfter := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	if etagAfter != baselineEtag || string(payloadAfter) != string(baselinePayload) {
		t.Fatalf("unchanged payload changed after the availability TTL expired")
	}
	calls, dirs := atomic.LoadInt64(&src.statCalls), atomic.LoadInt64(&src.infoCalls)
	if calls == 0 && dirs == 0 {
		t.Fatalf("availability pass did not re-run after TTL expiry (stats=%v)", srv.lib.LibraryCacheStats())
	}
	// Tree traversal must reuse the directory snapshot: only the directory
	// signature is probed, not every film path.
	if calls != 0 {
		t.Fatalf("TTL expiry re-probed %d individual film paths, want directory snapshot only", calls)
	}
	if dirs != 1 {
		t.Fatalf("TTL expiry directory probes = %d, want 1", dirs)
	}
}

// TestAvailabilityTTLReusesAcrossLargeLibraryProbes quantifies the M-4 win on
// the NAS layout (one directory per film, 120 films): the limit=1 probe and
// groups polls normally re-stat every film path, but inside the TTL they only
// reuse the shared availability result.
func TestAvailabilityTTLReusesAcrossLargeLibraryProbes(t *testing.T) {
	const films = 120
	srv, src, libraries := startupOverviewServer(t, films)
	now := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	srv.lib.availabilityTTL = 30 * time.Second
	srv.lib.availabilityNow = func() time.Time { return now }
	warmAvailabilityEntry(t, srv, libraries)
	srv.lib.ResetLibraryCacheStats()
	src.resetProbes()

	for i := 0; i < 10; i++ {
		srv.lib.OverviewPageJSON(1, 0, libraries, OverviewOptions{})
		srv.lib.OverviewGroupsJSON("all", 0, 24, "", libraries, "existing", "", "admin:admin")
	}
	if calls, dirs := atomic.LoadInt64(&src.statCalls), atomic.LoadInt64(&src.infoCalls); calls != 0 || dirs != 0 {
		t.Fatalf("20 polling requests inside TTL probed %d film paths / %d directories, want 0/0", calls, dirs)
	}
	stats := srv.lib.LibraryCacheStats()
	if stats["check_ttl_reuse"] < 20 {
		t.Fatalf("check_ttl_reuse = %d, want >= 20 (one per poll)", stats["check_ttl_reuse"])
	}

	// Before the TTL, the warm-up passes themselves still probe the catalog:
	// the cold build stats every film once and the availability pass that
	// primes the TTL stats once more (120 paths each on this layout).
	now = now.Add(31 * time.Second)
	src.resetProbes()
	srv.lib.OverviewPageJSON(1, 0, libraries, OverviewOptions{})
	if calls := atomic.LoadInt64(&src.statCalls); calls != films {
		t.Fatalf("after TTL expiry per-film probes = %d, want %d", calls, films)
	}
}

func TestAvailabilityTTLDelaysExternalDeletion(t *testing.T) {
	srv, src, root, now := newAvailabilityTTLServer(t, 30*time.Second)
	libs := src.libs
	warmAvailabilityEntry(t, srv, libs)
	baselineEtag, baselinePayload := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	if total := overviewTotal(t, baselinePayload); total != 3 {
		t.Fatalf("baseline total = %d, want 3", total)
	}

	// External deletion inside the TTL: the catalog keeps the film until the
	// TTL expires, and the request does not stat the media tree.
	if err := os.Remove(filepath.Join(root, "A-0002.mp4")); err != nil {
		t.Fatal(err)
	}
	src.resetProbes()
	etag, payload := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	if etag != baselineEtag || string(payload) != string(baselinePayload) {
		t.Fatalf("deletion inside the TTL changed the cached overview response")
	}
	if total := overviewTotal(t, payload); total != 3 {
		t.Fatalf("total inside TTL = %d, want 3 (deletion delayed by TTL)", total)
	}
	if calls, dirs := atomic.LoadInt64(&src.statCalls), atomic.LoadInt64(&src.infoCalls); calls != 0 || dirs != 0 {
		t.Fatalf("deletion inside TTL still probed stat: %d/%d", calls, dirs)
	}

	// One TTL later the deletion is detected and applied.
	*now = now.Add(31 * time.Second)
	src.resetProbes()
	etagAfter, payloadAfter := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	if etagAfter == baselineEtag {
		t.Fatal("deletion did not change the etag after TTL expiry")
	}
	if total := overviewTotal(t, payloadAfter); total != 2 {
		t.Fatalf("total after TTL expiry = %d, want 2", total)
	}
	// The same deletion response must carry a freshly read metrics snapshot
	// (not the pre-delete snapshot) so the next request's ETag stays stable.
	metrics := mustGet(mustParse(t, payloadAfter), "metrics").(*OrderedMap)
	if metricsTotal, _ := toFloat(mustGet(metrics, "total")); int(metricsTotal) != 2 {
		t.Fatalf("metrics.total in deletion response = %v, want 2", metricsTotal)
	}
	etagAgain, payloadAgain := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	if etagAgain != etagAfter {
		t.Fatal("deletion response etag changed on the very next request")
	}
	if againMetrics := mustGet(mustParse(t, payloadAgain), "metrics").(*OrderedMap); againMetrics.String("total") != "2" {
		t.Fatalf("next-request metrics.total = %v, want 2", againMetrics.String("total"))
	}
	if calls := atomic.LoadInt64(&src.statCalls); calls == 0 {
		t.Fatalf("TTL expiry did not re-probe the moved directory (stats=%v)", srv.lib.LibraryCacheStats())
	}
	src.mu.Lock()
	deleted := append([]string{}, src.deleted...)
	src.mu.Unlock()
	if len(deleted) == 0 || deleted[0] != "A-0002" {
		t.Fatalf("deleted catalog entries = %v, want A-0002", deleted)
	}
}

func TestAvailabilityTTLEmptyRootGuardKeepsFilms(t *testing.T) {
	srv, src, root, now := newAvailabilityTTLServer(t, 30*time.Second)
	libs := src.libs
	warmAvailabilityEntry(t, srv, libs)
	if _, payload := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{}); overviewTotal(t, payload) != 3 {
		t.Fatal("baseline total is not 3")
	}

	// The whole media root vanishes (unmounted share / empty bind source).
	// Even after the TTL expires, every judged path missing must not delete
	// the durable rows: a root that shows no present film is an unavailable
	// mount, not a library wipe.
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(31 * time.Second)
	src.resetProbes()
	_, payload := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	if total := overviewTotal(t, payload); total != 3 {
		t.Fatalf("unavailable root dropped films: total = %d, want 3", total)
	}
	src.mu.Lock()
	deleted := append([]string{}, src.deleted...)
	src.mu.Unlock()
	if len(deleted) != 0 {
		t.Fatalf("unavailable root deleted catalog entries: %v", deleted)
	}
}

func TestAvailabilityTTLInvalidationOnRevisionAndManualClear(t *testing.T) {
	// Catalog/revision change (library write, scrape completion, manual delete):
	// the collection signature changes, a new entry is built and the cached
	// availability result is not reused.
	srv, src, root, _ := newAvailabilityTTLServer(t, 30*time.Second)
	libs := src.libs
	warmAvailabilityEntry(t, srv, libs)
	srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	if err := os.Remove(filepath.Join(root, "A-0002.mp4")); err != nil {
		t.Fatal(err)
	}
	src.mu.Lock()
	src.revision++
	src.mu.Unlock()
	_, payload := srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	if total := overviewTotal(t, payload); total != 2 {
		t.Fatalf("revision change did not re-run the availability pass: total = %d, want 2", total)
	}

	// Manual refresh (ClearLibraryCaches) drops the TTL cache immediately.
	srv2, src2, root2, _ := newAvailabilityTTLServer(t, 30*time.Second)
	libs2 := src2.libs
	warmAvailabilityEntry(t, srv2, libs2)
	srv2.lib.OverviewPageJSON(24, 0, libs2, OverviewOptions{})
	if err := os.Remove(filepath.Join(root2, "A-0001.mp4")); err != nil {
		t.Fatal(err)
	}
	srv2.ClearLibraryCaches()
	_, payload2 := srv2.lib.OverviewPageJSON(24, 0, libs2, OverviewOptions{})
	if total := overviewTotal(t, payload2); total != 2 {
		t.Fatalf("manual cache clear did not re-check availability: total = %d, want 2", total)
	}
}

func TestAvailabilityRefreshQueryBypassesTTL(t *testing.T) {
	srv, src, root, _ := newAvailabilityTTLServer(t, 30*time.Second)
	store := srv.Users.(*MemoryUserStore)
	if _, err := store.UpsertUser("alice", "pw", "operator"); err != nil {
		t.Fatal(err)
	}
	user, _ := store.FindUser("alice")
	token := srv.Sessions.Create(*user)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	client := &http.Client{}
	auth := map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + token}
	get := func(target string) (*http.Response, []byte) {
		return doJSON(t, client, "GET", ts.URL+target, nil, auth)
	}
	pageTotal := func(body []byte) int {
		parsed := mustParse(t, body)
		total, _ := toFloat(mustGet(parsed, "total"))
		metrics := mustGet(parsed, "metrics").(*OrderedMap)
		metricsTotal, _ := toFloat(mustGet(metrics, "total"))
		if int(metricsTotal) != int(total) {
			t.Fatalf("metrics.total = %v, page total = %v", metricsTotal, total)
		}
		return int(total)
	}
	groupAllCount := func(body []byte) int {
		all := mustGet(mustParse(t, body), "all").(*OrderedMap)
		count, _ := toFloat(mustGet(all, "count"))
		return int(count)
	}

	if resp, body := get("/api/tasks?view=overview"); resp.StatusCode != 200 || pageTotal(body) != 3 {
		t.Fatalf("warm overview = %d total=%d body=%s", resp.StatusCode, pageTotal(body), body)
	}
	if resp, body := get("/api/tasks?view=overview"); resp.StatusCode != 200 || pageTotal(body) != 3 {
		t.Fatalf("second overview = %d total=%d", resp.StatusCode, pageTotal(body))
	}

	if err := os.Remove(filepath.Join(root, "A-0002.mp4")); err != nil {
		t.Fatal(err)
	}
	src.resetProbes()
	if resp, body := get("/api/tasks?view=overview"); resp.StatusCode != 200 || pageTotal(body) != 3 {
		t.Fatalf("normal poll inside TTL changed: %d total=%d", resp.StatusCode, pageTotal(body))
	}
	if resp, body := get("/api/tasks?view=overview&refresh=0"); resp.StatusCode != 200 || pageTotal(body) != 3 {
		t.Fatalf("refresh=0 inside TTL changed: %d total=%d", resp.StatusCode, pageTotal(body))
	}
	if calls, dirs := atomic.LoadInt64(&src.statCalls), atomic.LoadInt64(&src.infoCalls); calls != 0 || dirs != 0 {
		t.Fatalf("ordinary polling inside TTL probed stat: %d/%d", calls, dirs)
	}

	resp, body := get("/api/tasks?view=overview&refresh=1")
	if resp.StatusCode != 200 || pageTotal(body) != 2 {
		t.Fatalf("refresh=1 did not discover deletion: %d total=%d body=%s", resp.StatusCode, pageTotal(body), body)
	}
	etag := resp.Header.Get("ETag")
	if calls := atomic.LoadInt64(&src.statCalls); calls == 0 {
		t.Fatalf("refresh=1 did not run an availability pass (stats=%v)", srv.lib.LibraryCacheStats())
	}
	// The next ordinary request reuses the same response/ETag.
	respNext, bodyNext := get("/api/tasks?view=overview")
	if respNext.StatusCode != 200 || respNext.Header.Get("ETag") != etag || pageTotal(bodyNext) != 2 {
		t.Fatalf("post-refresh request changed etag/total: %d etag=%q body=%s", respNext.StatusCode, respNext.Header.Get("ETag"), bodyNext)
	}
	// 304 semantics preserved for the refreshed payload.
	resp304, body304 := doJSON(t, client, "GET", ts.URL+"/api/tasks?view=overview", nil,
		map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + token, "If-None-Match": etag})
	if resp304.StatusCode != 304 || len(body304) != 0 {
		t.Fatalf("conditional refresh response = %d body=%q", resp304.StatusCode, body304)
	}

	// overview-groups refresh uses the same explicit bypass.
	if resp, body := get("/api/tasks/overview-groups?by=all"); resp.StatusCode != 200 || groupAllCount(body) != 2 {
		t.Fatalf("warm groups = %d count=%d", resp.StatusCode, groupAllCount(body))
	}
	if err := os.Remove(filepath.Join(root, "A-0001.mp4")); err != nil {
		t.Fatal(err)
	}
	if resp, body := get("/api/tasks/overview-groups?by=all"); resp.StatusCode != 200 || groupAllCount(body) != 2 {
		t.Fatalf("normal groups inside TTL changed: %d count=%d", resp.StatusCode, groupAllCount(body))
	}
	if resp, body := get("/api/tasks/overview-groups?by=all&refresh=1"); resp.StatusCode != 200 || groupAllCount(body) != 1 {
		t.Fatalf("groups refresh=1 did not discover deletion: %d count=%d", resp.StatusCode, groupAllCount(body))
	}
	// Invalid refresh values keep the standard 422 query validation.
	if resp, _ := get("/api/tasks?view=overview&refresh=bogus"); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("invalid refresh status = %d, want 422", resp.StatusCode)
	}
	if resp, _ := get("/api/tasks/overview-groups?by=all&refresh=bogus"); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("invalid groups refresh status = %d, want 422", resp.StatusCode)
	}
}

func TestAvailabilityCacheBoundedAndConfigurable(t *testing.T) {
	// Env parsing: the default is the production 30s window; explicit seconds
	// and the diagnostic off switch are honored. TestMain pins the env to 0 for
	// the legacy per-request tests, so clear it before checking the default.
	t.Setenv(availabilityTTLEnv, "")
	if got := availabilityTTLFromEnv(); got != availabilityTTLDefault {
		t.Fatalf("default availability TTL = %v, want %v", got, availabilityTTLDefault)
	}
	t.Setenv(availabilityTTLEnv, "15")
	if got := availabilityTTLFromEnv(); got != 15*time.Second {
		t.Fatalf("configured availability TTL = %v, want 15s", got)
	}
	t.Setenv(availabilityTTLEnv, "0")
	if got := availabilityTTLFromEnv(); got != 0 {
		t.Fatalf("disabled availability TTL = %v, want 0", got)
	}
	t.Setenv(availabilityTTLEnv, "bogus")
	if got := availabilityTTLFromEnv(); got != availabilityTTLDefault {
		t.Fatalf("invalid availability TTL = %v, want default %v", got, availabilityTTLDefault)
	}
	t.Setenv(availabilityTTLEnv, "")

	// The availability cache never grows without bound across generations.
	srv, src, _, _ := newAvailabilityTTLServer(t, 30*time.Second)
	libs := src.libs
	warmAvailabilityEntry(t, srv, libs)
	for i := 0; i < availabilityCacheMax*2; i++ {
		src.mu.Lock()
		src.revision++
		src.mu.Unlock()
		srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
		srv.lib.OverviewPageJSON(24, 0, libs, OverviewOptions{})
	}
	srv.lib.mu.Lock()
	size := len(srv.lib.availability)
	srv.lib.mu.Unlock()
	if size > availabilityCacheMax {
		t.Fatalf("availability cache grew to %d entries, cap %d", size, availabilityCacheMax)
	}
}
