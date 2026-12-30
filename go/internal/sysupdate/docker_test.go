package sysupdate

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type rewriteTransport struct {
	base *url.URL
}

func (t *rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = t.base.Scheme
	clone.URL.Host = t.base.Host
	clone.Host = t.base.Host
	return http.DefaultTransport.RoundTrip(clone)
}

type fakeDocker struct {
	mu sync.Mutex

	selfID       string
	selfName     string
	selfHostname string
	selfImageRef string
	selfImageID  string
	newImageID   string

	oldHasScript  bool
	newHasScript  bool
	pullStream    string
	pullStatus    int
	pullErrorBody string
	pullGate      chan struct{}
	pullStarted   chan struct{}

	helpers       map[string]string
	helperImages  []string
	helperBodies  []map[string]any
	started       []string
	removed       []string
	archives      []string
	pulls         []string
	helperCounter int
}

func newFakeDocker() *fakeDocker {
	return &fakeDocker{
		selfID:       "oldcontainerid0123456789",
		selfName:     "javsp-web-fnos",
		selfHostname: "oldcontaine",
		selfImageRef: DefaultImage + ":latest",
		selfImageID:  "sha256:oldimage",
		newImageID:   "sha256:newimage",
		oldHasScript: true,
		newHasScript: true,
		helpers:      map[string]string{},
	}
}

func (f *fakeDocker) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		path := r.URL.Path
		switch {
		case r.Method == http.MethodGet && path == "/_ping":
			_, _ = io.WriteString(w, "OK")
		case r.Method == http.MethodGet && path == "/containers/json":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"Id":    f.selfID,
				"Names": []string{"/" + f.selfName},
				"State": "running",
			}})
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
			id := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/json")
			if id == f.selfID || id == f.selfHostname || id == f.selfName {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"Id":    f.selfID,
					"Name":  "/" + f.selfName,
					"Image": f.selfImageID,
					"Config": map[string]any{
						"Hostname": f.selfHostname,
						"Image":    f.selfImageRef,
					},
					"State": map[string]any{"Running": true, "Status": "running"},
				})
				return
			}
			http.NotFound(w, r)
		case r.Method == http.MethodPost && path == "/images/create":
			query := r.URL.Query()
			f.pulls = append(f.pulls, query.Get("fromImage")+"|"+query.Get("tag"))
			if f.pullStarted != nil {
				select {
				case <-f.pullStarted:
				default:
					close(f.pullStarted)
				}
			}
			gate := f.pullGate
			f.mu.Unlock()
			if gate != nil {
				<-gate
			}
			f.mu.Lock()
			status := f.pullStatus
			if status == 0 {
				status = http.StatusOK
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			if status == http.StatusOK {
				stream := f.pullStream
				if stream == "" {
					stream = "{\"status\":\"Pulling\"}\n{\"status\":\"Downloaded\"}\n"
				}
				_, _ = io.WriteString(w, stream)
				return
			}
			body := f.pullErrorBody
			if body == "" {
				body = `{"message":"pull failed"}`
			}
			_, _ = io.WriteString(w, body)
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/json"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": f.newImageID})
		case r.Method == http.MethodPost && path == "/containers/create":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			image, _ := body["Image"].(string)
			f.helperCounter++
			id := fmt.Sprintf("helper-%d", f.helperCounter)
			f.helpers[id] = image
			f.helperImages = append(f.helperImages, image)
			f.helperBodies = append(f.helperBodies, body)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": id})
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/archive"):
			id := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/archive")
			f.archives = append(f.archives, id+"|"+r.URL.Query().Get("path"))
			image := f.helpers[id]
			has := false
			switch image {
			case f.selfImageID:
				has = f.oldHasScript
			case f.newImageID:
				has = f.newHasScript
			}
			if has {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("tar"))
				return
			}
			http.NotFound(w, r)
		case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/start"):
			id := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/start")
			f.started = append(f.started, id)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && strings.HasPrefix(path, "/containers/"):
			id := strings.TrimPrefix(path, "/containers/")
			f.removed = append(f.removed, id)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})
}

func dockerTestService(t *testing.T, fake *fakeDocker) (*Service, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(fake.handler())
	t.Cleanup(server.Close)
	base, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	svc := New(Options{
		DockerSocket:    DefaultDockerSocket,
		Hostname:        fake.selfHostname,
		DockerTransport: &rewriteTransport{base: base},
		Version:         "1.1.44",
		Revision:        "rev-new",
	})
	if svc.Mode() != ModeDocker || !svc.Configured() {
		t.Fatalf("service not in docker mode: mode=%q configured=%v status=%+v", svc.Mode(), svc.Configured(), svc.Status())
	}
	return svc, server
}

func TestDockerStatusWithoutSocketShowsMinimalComposeHint(t *testing.T) {
	svc := New(Options{DockerSocket: filepath.Join(t.TempDir(), "missing.sock"), Version: "1.1.44"})
	status := svc.Status()
	if status.Configured || status.Mode != "" || status.DockerAvailable {
		t.Fatalf("status without socket = %+v", status)
	}
	if status.Hint != DockerSocketHint {
		t.Fatalf("hint = %q, want %q", status.Hint, DockerSocketHint)
	}
	if !strings.Contains(status.Hint, "/var/run/docker.sock:/var/run/docker.sock") {
		t.Fatalf("hint missing compose mount: %q", status.Hint)
	}
	for _, forbidden := range []string{"install.sh", "docker-compose.override", "Watchtower", "JAVSP_UPDATE_"} {
		if strings.Contains(status.Hint, forbidden) {
			t.Fatalf("hint leaked legacy instruction %q: %s", forbidden, status.Hint)
		}
	}
	if _, err := svc.RunDocker(); err == nil || !strings.Contains(err.Error(), ErrNotConfigured.Error()) {
		t.Fatalf("RunDocker without socket error = %v", err)
	}
}

func TestDockerStatusReportsModeAndNoDaemonSecrets(t *testing.T) {
	fake := newFakeDocker()
	svc, _ := dockerTestService(t, fake)
	status := svc.Status()
	if !status.Configured || status.Mode != ModeDocker || !status.DockerAvailable {
		t.Fatalf("status = %+v", status)
	}
	if status.Image != DefaultImage || status.ImageTag != "latest" || status.TargetImage != DefaultImage+":latest" {
		t.Fatalf("image fields = %+v", status)
	}
	if status.ImageID != fake.selfImageID {
		t.Fatalf("image_id = %q", status.ImageID)
	}
	if status.Hint != "" {
		t.Fatalf("configured hint = %q", status.Hint)
	}
	if status.Version != "1.1.44" || status.Revision != "rev-new" || status.StartedAt == "" {
		t.Fatalf("version fields = %+v", status)
	}
	raw, _ := json.Marshal(status)
	for _, forbidden := range []string{"sha256:oldimage-secret", "Authorization", "Bearer", "JAVSP_UPDATE_TOKEN"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("status leaked %q: %s", forbidden, raw)
		}
	}
}

func TestDockerPullStreamErrorFailsWithoutHelperOrStateLie(t *testing.T) {
	fake := newFakeDocker()
	fake.pullStream = "{\"status\":\"Pulling\"}\n{\"errorDetail\":{\"message\":\"manifest unknown\"},\"error\":\"manifest unknown\"}\n"
	svc, _ := dockerTestService(t, fake)
	result, err := svc.RunDocker()
	if err == nil {
		t.Fatalf("RunDocker succeeded: %+v", result)
	}
	if !strings.Contains(err.Error(), "manifest unknown") {
		t.Fatalf("error = %v", err)
	}
	if result.Accepted || result.AlreadyLatest {
		t.Fatalf("result = %+v", result)
	}
	if len(fake.helperImages) != 0 {
		t.Fatalf("helper created despite pull error: %v", fake.helperImages)
	}
	status := svc.Status()
	if status.Upgrading || status.State != StateFailed || !strings.Contains(status.Detail, "manifest unknown") {
		t.Fatalf("status after pull error = %+v", status)
	}
	if len(fake.pulls) != 1 || fake.pulls[0] != DefaultImage+"|latest" {
		t.Fatalf("pulls = %v", fake.pulls)
	}
}

func TestDockerAlreadyLatestDoesNotCreateHelper(t *testing.T) {
	fake := newFakeDocker()
	fake.newImageID = fake.selfImageID
	svc, _ := dockerTestService(t, fake)
	result, err := svc.RunDocker()
	if err != nil {
		t.Fatalf("RunDocker: %v", err)
	}
	if !result.AlreadyLatest || result.Accepted {
		t.Fatalf("result = %+v", result)
	}
	if len(fake.helperImages) != 0 || len(fake.started) != 0 {
		t.Fatalf("helper created for already-latest: images=%v started=%v", fake.helperImages, fake.started)
	}
	if status := svc.Status(); status.Upgrading || status.State != StateIdle || status.Detail != "已是最新版本" {
		t.Fatalf("status = %+v", status)
	}
}

func TestDockerRunCreatesFixedHelperAndAccepts(t *testing.T) {
	fake := newFakeDocker()
	svc, _ := dockerTestService(t, fake)
	result, err := svc.RunDocker()
	if err != nil {
		t.Fatalf("RunDocker: %v", err)
	}
	if !result.Accepted || result.AlreadyLatest {
		t.Fatalf("result = %+v", result)
	}
	if result.TargetImage != DefaultImage+":latest" {
		t.Fatalf("target = %q", result.TargetImage)
	}
	if len(fake.helperImages) != 1 || fake.helperImages[0] != fake.selfImageID {
		t.Fatalf("helper images = %v, want current image", fake.helperImages)
	}
	body := fake.helperBodies[0]
	if body["Image"] != fake.selfImageID {
		t.Fatalf("helper image = %v", body["Image"])
	}
	entrypoint, _ := body["Entrypoint"].([]any)
	if len(entrypoint) != 1 || entrypoint[0] != "python3" {
		t.Fatalf("entrypoint = %v", body["Entrypoint"])
	}
	cmd, _ := body["Cmd"].([]any)
	joined := make([]string, 0, len(cmd))
	for _, part := range cmd {
		joined = append(joined, fmt.Sprint(part))
	}
	cmdText := strings.Join(joined, " ")
	for _, want := range []string{
		helperScriptPath, "--old-id", fake.selfID, "--old-name", fake.selfName,
		"--new-image", fake.newImageID, "--new-image-ref", DefaultImage + ":latest",
	} {
		if !strings.Contains(cmdText, want) {
			t.Fatalf("helper cmd %q missing %q", cmdText, want)
		}
	}
	hostConfig, _ := body["HostConfig"].(map[string]any)
	if hostConfig["NetworkMode"] != "none" || hostConfig["AutoRemove"] != true {
		t.Fatalf("helper host config = %v", hostConfig)
	}
	binds, _ := hostConfig["Binds"].([]any)
	if len(binds) != 1 || binds[0] != "/var/run/docker.sock:/var/run/docker.sock" {
		t.Fatalf("helper binds = %v", binds)
	}
	if len(fake.started) != 1 || fake.started[0] != "helper-1" {
		t.Fatalf("started = %v", fake.started)
	}
	if len(fake.removed) != 0 {
		t.Fatalf("helper removed on success: %v", fake.removed)
	}
	status := svc.Status()
	if !status.Upgrading || status.State != StateAccepted {
		t.Fatalf("status after accept = %+v", status)
	}
}

func TestDockerHelperFallsBackToNewImageWhenCurrentLacksScript(t *testing.T) {
	fake := newFakeDocker()
	fake.oldHasScript = false
	fake.newHasScript = true
	svc, _ := dockerTestService(t, fake)
	result, err := svc.RunDocker()
	if err != nil {
		t.Fatalf("RunDocker: %v", err)
	}
	if !result.Accepted {
		t.Fatalf("result = %+v", result)
	}
	if len(fake.helperImages) != 2 || fake.helperImages[0] != fake.selfImageID || fake.helperImages[1] != fake.newImageID {
		t.Fatalf("helper images = %v", fake.helperImages)
	}
	if len(fake.removed) != 1 || fake.removed[0] != "helper-1" {
		t.Fatalf("removed = %v", fake.removed)
	}
	if len(fake.started) != 1 || fake.started[0] != "helper-2" {
		t.Fatalf("started = %v", fake.started)
	}
}

func TestDockerMissingScriptFailsWithoutTouchingCurrentContainer(t *testing.T) {
	fake := newFakeDocker()
	fake.oldHasScript = false
	fake.newHasScript = false
	svc, _ := dockerTestService(t, fake)
	if _, err := svc.RunDocker(); err == nil || !strings.Contains(err.Error(), "升级助手脚本缺失") {
		t.Fatalf("RunDocker error = %v", err)
	}
	if len(fake.started) != 0 {
		t.Fatalf("helper started without script: %v", fake.started)
	}
	if len(fake.helperImages) != 2 {
		t.Fatalf("helper attempts = %v", fake.helperImages)
	}
	for _, id := range fake.removed {
		if id == fake.selfID || id == fake.selfName {
			t.Fatalf("touched current container: %v", fake.removed)
		}
	}
	status := svc.Status()
	if status.Upgrading || status.State != StateFailed {
		t.Fatalf("status = %+v", status)
	}
}

func TestDockerRepoDerivedFromCurrentContainerAndTargetNote(t *testing.T) {
	fake := newFakeDocker()
	fake.selfImageRef = "registry.example/team/javsp@sha256:deadbeef"
	svc, _ := dockerTestService(t, fake)
	status := svc.Status()
	if status.Image != "registry.example/team/javsp" || status.TargetImage != "registry.example/team/javsp:latest" {
		t.Fatalf("status images = %+v", status)
	}
	if !strings.Contains(status.TargetNote, "digest") || !strings.Contains(status.TargetNote, ":latest") {
		t.Fatalf("target note = %q", status.TargetNote)
	}
	if _, err := svc.RunDocker(); err != nil {
		t.Fatalf("RunDocker: %v", err)
	}
	if len(fake.pulls) != 1 || fake.pulls[0] != "registry.example/team/javsp|latest" {
		t.Fatalf("pulls = %v", fake.pulls)
	}
}

func TestDockerLocalImageTagFallsBackToDefaultRepository(t *testing.T) {
	fake := newFakeDocker()
	fake.selfImageRef = "javsp-local:v1.1.43-1ac894a06f3e7f06b69f95ed48fda97484abb85c"
	svc, _ := dockerTestService(t, fake)
	status := svc.Status()
	if status.Image != DefaultImage || status.TargetImage != DefaultImage+":latest" {
		t.Fatalf("status images = %+v", status)
	}
	if !strings.Contains(status.TargetNote, DefaultImage) || !strings.Contains(status.TargetNote, "Compose") {
		t.Fatalf("target note = %q", status.TargetNote)
	}
	result, err := svc.RunDocker()
	if err != nil {
		t.Fatalf("RunDocker: %v", err)
	}
	if result.ImageRepo != DefaultImage || result.TargetImage != DefaultImage+":latest" {
		t.Fatalf("result = %+v", result)
	}
	if len(fake.pulls) != 1 || fake.pulls[0] != DefaultImage+"|latest" {
		t.Fatalf("pulls = %v", fake.pulls)
	}
	cmd, _ := fake.helperBodies[0]["Cmd"].([]any)
	joined := make([]string, 0, len(cmd))
	for _, part := range cmd {
		joined = append(joined, fmt.Sprint(part))
	}
	cmdText := strings.Join(joined, " ")
	if !strings.Contains(cmdText, "--new-image-ref "+DefaultImage+":latest") {
		t.Fatalf("helper cmd = %q", cmdText)
	}
}

func TestDockerImageIDOrLocalPathFallsBackToDefaultRepository(t *testing.T) {
	cases := []string{
		"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"javsp-local@sha256:deadbeef",
		"local/javsp:v1.1.43",
		"../evil",
		"",
		"ghcr.io/cruz0407/javsp-web-fnos:latest",
		"ghcr.io/cruz0407/javsp-web-fnos@sha256:deadbeef",
		"registry.example/team/javsp:v1.1.43",
		"registry:5000/team/app:tag",
		"localhost:5000/javsp:latest",
	}
	for _, ref := range cases {
		ctr := dockerContainer{}
		ctr.Config.Image = ref
		repo, target, note := (&Service{}).dockerTarget(ctr)
		want := DefaultImage
		switch ref {
		case "ghcr.io/cruz0407/javsp-web-fnos:latest", "ghcr.io/cruz0407/javsp-web-fnos@sha256:deadbeef":
			want = DefaultImage
		case "registry.example/team/javsp:v1.1.43":
			want = "registry.example/team/javsp"
		case "registry:5000/team/app:tag":
			want = "registry:5000/team/app"
		case "localhost:5000/javsp:latest":
			want = "localhost:5000/javsp"
		}
		if repo != want || target != want+":latest" {
			t.Fatalf("dockerTarget(%q) = %q/%q, want %q", ref, repo, target, want)
		}
		if want != DefaultImage && strings.Contains(note, "官方仓库") {
			t.Fatalf("registry ref %q got local-fallback note %q", ref, note)
		}
	}
}

func TestDockerPullHTTPErrorIncludesSanitizedMessage(t *testing.T) {
	fake := newFakeDocker()
	fake.pullStatus = http.StatusNotFound
	fake.pullErrorBody = `{"message":"manifest unknown: Authorization: Bearer super-secret-token\nline2"}`
	svc, _ := dockerTestService(t, fake)
	_, err := svc.RunDocker()
	if err == nil {
		t.Fatal("RunDocker succeeded on HTTP 404")
	}
	msg := err.Error()
	if !strings.Contains(msg, "拉取镜像失败（Docker HTTP 404：manifest unknown") {
		t.Fatalf("error = %q", msg)
	}
	if strings.Contains(msg, "super-secret-token") || strings.Contains(msg, "\n") || strings.Contains(msg, "Bearer super") {
		t.Fatalf("error leaked credentials/control chars: %q", msg)
	}
	if len(fake.helperImages) != 0 {
		t.Fatalf("helper created despite HTTP 404: %v", fake.helperImages)
	}
	status := svc.Status()
	if status.State != StateFailed || strings.Contains(status.Detail, "super-secret-token") || !strings.Contains(status.Detail, "manifest unknown") {
		t.Fatalf("status = %+v", status)
	}
}

func TestDockerRunConcurrentRequestReturnsConflict(t *testing.T) {
	fake := newFakeDocker()
	fake.pullGate = make(chan struct{})
	fake.pullStarted = make(chan struct{})
	svc, _ := dockerTestService(t, fake)
	done := make(chan error, 1)
	go func() {
		_, err := svc.RunDocker()
		done <- err
	}()
	select {
	case <-fake.pullStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("pull did not start")
	}
	if _, err := svc.RunDocker(); err != ErrBusy {
		t.Fatalf("second RunDocker error = %v, want ErrBusy", err)
	}
	close(fake.pullGate)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("first RunDocker: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("first RunDocker did not finish")
	}
}

func TestDockerHandlerAlreadyLatestAndErrorResponses(t *testing.T) {
	fake := newFakeDocker()
	fake.newImageID = fake.selfImageID
	svc, _ := dockerTestService(t, fake)
	mux := http.NewServeMux()
	RegisterRoutes(mux, nil, svc)
	server := httptest.NewServer(mux)
	defer server.Close()

	resp, err := http.Get(server.URL + "/api/system-update/status")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"mode":"docker"`) || !strings.Contains(string(body), `"docker_available":true`) {
		t.Fatalf("status = %d %s", resp.StatusCode, body)
	}

	resp, err = http.Post(server.URL+"/api/system-update/run", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"already_latest":true`) {
		t.Fatalf("already latest run = %d %s", resp.StatusCode, body)
	}

	// A pull failure is reported as an error, never a fake 202.
	fake.newImageID = "sha256:newimage"
	fake.pullStream = "{\"error\":\"unauthorized: bad token\"}\n"
	resp, err = http.Post(server.URL+"/api/system-update/run", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), "拉取镜像失败") {
		t.Fatalf("pull failure run = %d %s", resp.StatusCode, body)
	}
}

func TestSplitImageRepoAndValidRepo(t *testing.T) {
	cases := []struct {
		ref    string
		repo   string
		tag    string
		digest bool
		valid  bool
	}{
		{"ghcr.io/cruz0407/javsp-web-fnos:latest", "ghcr.io/cruz0407/javsp-web-fnos", "latest", false, true},
		{"ghcr.io/cruz0407/javsp-web-fnos", "ghcr.io/cruz0407/javsp-web-fnos", "", false, true},
		{"ghcr.io/cruz0407/javsp-web-fnos:v1.2", "ghcr.io/cruz0407/javsp-web-fnos", "v1.2", false, true},
		{"ghcr.io/cruz0407/javsp-web-fnos@sha256:abc", "ghcr.io/cruz0407/javsp-web-fnos", "", true, true},
		{"registry:5000/team/app:tag", "registry:5000/team/app", "tag", false, true},
		{"javsp-local:v1.1.43-1ac894a06f3e7f06b69f95ed48fda97484abb85c", "javsp-local", "v1.1.43-1ac894a06f3e7f06b69f95ed48fda97484abb85c", false, true},
		{"../evil", "../evil", "", false, false},
	}
	for _, tc := range cases {
		repo, tag, digest := splitImageRepo(tc.ref)
		if repo != tc.repo || tag != tc.tag || digest != tc.digest {
			t.Fatalf("splitImageRepo(%q) = %q/%q/%v", tc.ref, repo, tag, digest)
		}
		if validRepo(repo) != tc.valid {
			t.Fatalf("validRepo(%q) = %v, want %v", repo, validRepo(repo), tc.valid)
		}
	}
}

func TestDockerClientResolveSelfByCustomHostnameViaList(t *testing.T) {
	fake := newFakeDocker()
	fake.selfHostname = "custom-host"
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	base, _ := url.Parse(server.URL)
	client := newDockerClient(DefaultDockerSocket, time.Second, &rewriteTransport{base: base})
	ctr, err := client.resolveSelf(context.Background(), "custom-host")
	if err != nil {
		t.Fatalf("resolveSelf: %v", err)
	}
	if ctr.ID != fake.selfID {
		t.Fatalf("resolved = %+v", ctr)
	}
}
