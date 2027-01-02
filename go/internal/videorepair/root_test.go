package videorepair

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestParseDeployGate(t *testing.T) {
	cases := map[string]DeployGate{
		"":    DeployGateAuto,
		"  ":  DeployGateAuto,
		"0":   DeployGateForceOff,
		" 0 ": DeployGateForceOff,
		"1":   DeployGateForceOn,
		"yes": DeployGateAuto,
	}
	for raw, want := range cases {
		if got := ParseDeployGate(raw); got != want {
			t.Fatalf("ParseDeployGate(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestExplicitEnvZeroIsDeploymentDisabled(t *testing.T) {
	t.Setenv("JAVSP_REPAIR_TEST_SANDBOX", "1")
	root := t.TempDir()
	tools := ToolsStatus{Available: true}
	m := NewManager(Deps{
		DataDir: t.TempDir(), Root: root, DeployGate: DeployGateForceOff, ToolsStatus: &tools,
		ResolveFilm: func(ctx context.Context, filmID string) (*FilmTarget, error) {
			return &FilmTarget{FilmID: filmID, FilmIDs: []string{filmID}, Path: filepath.Join(root, "DEMO-1", "DEMO-1.mp4")}, nil
		},
	})
	m.Start(context.Background())
	waitStartupRecovery(t, m)
	defer m.Close()
	if available, code, reason := m.Availability(); available || code != CodeDeploymentDisabled {
		t.Fatalf("explicit env=0 must report DEPLOYMENT_DISABLED, got %v %s %s", available, code, reason)
	}
	if _, err := m.Preview(context.Background(), "admin", PreviewRequest{FilmIDs: []string{"f1"}}); CodeOf(err) != CodeDeploymentDisabled {
		t.Fatalf("preview under kill switch = %v, want DEPLOYMENT_DISABLED", err)
	}
	// The kill switch cannot be bypassed by the admin policy; persisting the
	// switch still succeeds so the UI can show the saved intent honestly.
	p, err := m.Policy()
	if err != nil {
		t.Fatal(err)
	}
	enabled := true
	if _, err := m.UpdateSettings(context.Background(), "admin", SettingsRequest{
		RequestID: "settings-kill-1", Version: p.Version, Enabled: &enabled,
	}); err != nil {
		t.Fatalf("settings save under kill switch: %v", err)
	}
	if available, code, _ := m.Availability(); available || code != CodeDeploymentDisabled {
		t.Fatalf("kill switch must remain DEPLOYMENT_DISABLED after policy enable, got %v %s", available, code)
	}
	dep := m.Deployment()
	if dep["gate"] != string(DeployGateForceOff) {
		t.Fatalf("deployment gate = %v", dep)
	}
}

func TestAdminPolicyDefaultsOffAndPersistsAcrossRestart(t *testing.T) {
	t.Setenv("JAVSP_REPAIR_TEST_SANDBOX", "1")
	dataDir := t.TempDir()
	root := t.TempDir()
	tools := ToolsStatus{Available: true}
	newManager := func() *Manager {
		m := NewManager(Deps{
			DataDir: dataDir, Root: root, DeployGate: DeployGateAuto, ToolsStatus: &tools,
			ResolveFilm: func(ctx context.Context, filmID string) (*FilmTarget, error) {
				return nil, failf(CodeNotFound, "none")
			},
		})
		m.Start(context.Background())
		waitStartupRecovery(t, m)
		return m
	}
	m1 := newManager()
	if available, code, reason := m1.Availability(); !available {
		t.Fatalf("default deployment gate + auto root must be available, got %s %s", code, reason)
	}
	p, err := m1.Policy()
	if err != nil {
		t.Fatal(err)
	}
	if p.Enabled {
		t.Fatal("default policy.enabled must stay false (admin must enable in UI)")
	}
	enabled := true
	if _, err := m1.UpdateSettings(context.Background(), "admin", SettingsRequest{
		RequestID: "settings-persist-1", Version: p.Version, Enabled: &enabled,
	}); err != nil {
		t.Fatalf("enable via settings: %v", err)
	}
	m1.Close()

	m2 := newManager()
	defer m2.Close()
	p2, err := m2.Policy()
	if err != nil {
		t.Fatal(err)
	}
	if !p2.Enabled {
		t.Fatalf("policy.enabled must persist across restart: %+v", p2)
	}
	queue, err := m2.Snapshot(context.Background(), "admin", "", "", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if queue["available"] != true {
		t.Fatalf("restarted manager must stay available without env: %v %v", queue["available"], queue["reason_code"])
	}
}

func TestAutoRootDerivationAndContainment(t *testing.T) {
	t.Setenv("JAVSP_REPAIR_TEST_SANDBOX", "1")
	tools := ToolsStatus{Available: true}
	mediaDir := t.TempDir()
	missing := filepath.Join(t.TempDir(), "missing")
	filmDir := filepath.Join(mediaDir, "DEMO-101")
	if err := os.MkdirAll(filmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	filmPath := filepath.Join(filmDir, "DEMO-101.mp4")
	if err := os.WriteFile(filmPath, []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := NewManager(Deps{
		DataDir: t.TempDir(), DeployGate: DeployGateAuto,
		MediaDirs: []string{missing, mediaDir}, ToolsStatus: &tools,
		ResolveFilm: func(ctx context.Context, filmID string) (*FilmTarget, error) {
			return &FilmTarget{FilmID: filmID, FilmIDs: []string{filmID}, Path: filmPath}, nil
		},
	})
	m.Start(context.Background())
	waitStartupRecovery(t, m)
	defer m.Close()
	if available, code, reason := m.Availability(); !available {
		t.Fatalf("auto media dir root must be available, got %s %s", code, reason)
	}
	if m.Deployment()["root_source"] != "media_dir" {
		t.Fatalf("root source = %v", m.Deployment())
	}
	if rel, err := m.relativeUnderRoot(filmPath); err != nil || rel != "DEMO-101/DEMO-101.mp4" {
		t.Fatalf("target under auto root: rel=%q err=%v", rel, err)
	}
	outside := filepath.Join(t.TempDir(), "OTHER-1", "OTHER-1.mp4")
	if _, err := m.relativeUnderRoot(outside); CodeOf(err) != CodeConflict {
		t.Fatalf("target outside auto root must be rejected, got %v", err)
	}

	// No usable candidate -> explicit ROOT_UNAVAILABLE with actionable reason.
	mNone := NewManager(Deps{
		DataDir: t.TempDir(), DeployGate: DeployGateAuto,
		MediaDirs: []string{missing}, ToolsStatus: &tools,
	})
	mNone.Start(context.Background())
	waitStartupRecovery(t, mNone)
	defer mNone.Close()
	if available, code, reason := mNone.Availability(); available || code != CodeRootUnavailable ||
		!strings.Contains(reason, "JAVSP_REPAIR_ROOT") {
		t.Fatalf("missing root must report ROOT_UNAVAILABLE with hint, got %v %s %s", available, code, reason)
	}
	if mNone.Deployment()["root_source"] != "none" {
		t.Fatalf("missing root source = %v", mNone.Deployment())
	}

	// Indexed video fallback derives the common media root automatically.
	otherDir := filepath.Join(mediaDir, "DEMO-102")
	if err := os.MkdirAll(otherDir, 0o755); err != nil {
		t.Fatal(err)
	}
	otherPath := filepath.Join(otherDir, "DEMO-102.mp4")
	if err := os.WriteFile(otherPath, []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	mIndexed := NewManager(Deps{
		DataDir: t.TempDir(), DeployGate: DeployGateAuto, ToolsStatus: &tools,
		IndexedPaths: func() []string { return []string{filmPath, otherPath} },
	})
	mIndexed.Start(context.Background())
	waitStartupRecovery(t, mIndexed)
	defer mIndexed.Close()
	if available, code, reason := mIndexed.Availability(); !available {
		t.Fatalf("indexed fallback root must be available, got %s %s", code, reason)
	}
	if mIndexed.Deployment()["root_source"] != "indexed" {
		t.Fatalf("indexed root source = %v", mIndexed.Deployment())
	}
	if filepath.Clean(mIndexed.root) != filepath.Clean(mediaDir) {
		t.Fatalf("indexed common root = %q, want %q", mIndexed.root, mediaDir)
	}
}

func TestExplicitRootNotDirectoryReportsRootUnavailable(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("non-Linux sandbox path check")
	}
	t.Setenv("JAVSP_REPAIR_TEST_SANDBOX", "1")
	rootFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(rootFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	tools := ToolsStatus{Available: true}
	m := NewManager(Deps{
		DataDir: t.TempDir(), Root: rootFile, DeployGate: DeployGateAuto, ToolsStatus: &tools,
	})
	m.Start(context.Background())
	waitStartupRecovery(t, m)
	defer m.Close()
	if available, code, _ := m.Availability(); available || code != CodeRootUnavailable {
		t.Fatalf("explicit file root must report ROOT_UNAVAILABLE, got %v %s", available, code)
	}
}

func TestNonLinuxPlatformUnsupportedReason(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("stub platform only on non-Linux")
	}
	t.Setenv("JAVSP_REPAIR_TEST_SANDBOX", "")
	root := t.TempDir()
	tools := ToolsStatus{Available: true}
	m := NewManager(Deps{
		DataDir: t.TempDir(), Root: root, DeployGate: DeployGateAuto, ToolsStatus: &tools,
	})
	m.Start(context.Background())
	waitStartupRecovery(t, m)
	defer m.Close()
	if available, code, _ := m.Availability(); available || code != CodePlatformUnsupported {
		t.Fatalf("non-Linux stub must report PLATFORM_UNSUPPORTED, got %v %s", available, code)
	}
}

func TestIndexedRootCandidates(t *testing.T) {
	paths := []string{
		filepath.Join(t.TempDir(), "media", "A", "a.mp4"),
		filepath.Join(t.TempDir(), "media", "B", "b.mp4"),
	}
	candidates := IndexedRootCandidates(paths)
	if len(candidates) == 0 {
		t.Fatal("expected at least one candidate")
	}
	for _, candidate := range candidates {
		if isFilesystemRoot(candidate) {
			t.Fatalf("candidate must never be a filesystem root: %q", candidate)
		}
	}
}
