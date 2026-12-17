package organize

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOrganizationPathsFixture(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "naming_cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	type namingCase struct {
		Name        string   `json:"name"`
		Basename    string   `json:"basename"`
		Files       []string `json:"files"`
		PartNumbers []int    `json:"part_numbers"`
		Want        []string `json:"want"`
	}
	var cases []namingCase
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("fixture is empty")
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			saveDir := t.TempDir()
			movie := &Movie{Basename: tc.Basename, Files: tc.Files, PartNumbers: tc.PartNumbers, SaveDir: saveDir}
			got := movie.OrganizationPaths()
			if len(got) != len(tc.Want) {
				t.Fatalf("paths = %v, want %v", got, tc.Want)
			}
			for i, want := range tc.Want {
				if expected := filepath.Join(saveDir, want); got[i] != expected {
					t.Errorf("path[%d] = %q, want %q", i, got[i], expected)
				}
			}
		})
	}
}

func TestPythonSplitext(t *testing.T) {
	cases := []struct{ path, root, ext string }{
		{"TEST-001.mp4", "TEST-001", ".mp4"},
		{"a.b.mkv", "a.b", ".mkv"},
		{"noext", "noext", ""},
		{".mp4", ".mp4", ""},
		{"..hidden", "..hidden", ""},
		{"a.", "a", "."},
		{filepath.Join("dir.x", "file.mp4"), filepath.Join("dir.x", "file"), ".mp4"},
		{filepath.Join("dir.x", ".hidden"), filepath.Join("dir.x", ".hidden"), ""},
	}
	for _, tc := range cases {
		root, ext := pythonSplitext(tc.path)
		if root != tc.root || ext != tc.ext {
			t.Errorf("splitext(%q) = (%q,%q), want (%q,%q)", tc.path, root, ext, tc.root, tc.ext)
		}
	}
}

func TestOrganizationConflicts(t *testing.T) {
	saveDir := t.TempDir()
	for _, name := range []string{
		"TEST-001.mp4", "TEST-001.MKV", "test-001.strm", "TEST-001.nfo",
		"TEST-001.mp4.txt", "TEST-002.mp4",
	} {
		writeFile(t, filepath.Join(saveDir, name), []byte("x"))
	}
	movie := &Movie{SaveDir: saveDir}
	destination := filepath.Join(saveDir, "TEST-001.mp4")
	got, err := movie.OrganizationConflicts(destination)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		destination:                             true,
		filepath.Join(saveDir, "TEST-001.MKV"):  true,
		filepath.Join(saveDir, "test-001.strm"): true,
	}
	if len(got) != len(want) {
		t.Fatalf("conflicts = %v", got)
	}
	for _, path := range got {
		if !want[path] {
			t.Errorf("unexpected conflict %q", path)
		}
	}

	// Destination absent is not listed, only existing same-stem videos.
	got, err = movie.OrganizationConflicts(filepath.Join(saveDir, "TEST-003.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("conflicts for new stem = %v", got)
	}

	nested := filepath.Join(saveDir, "nested")
	writeFile(t, filepath.Join(nested, "OTHER-001.avi"), []byte("x"))
	movie.SaveDir = nested
	got, err = movie.OrganizationConflicts(filepath.Join(nested, "OTHER-001.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != filepath.Join(nested, "OTHER-001.avi") {
		t.Fatalf("nested conflicts = %v", got)
	}
}

func TestPrepareOrganizationInvalidPolicy(t *testing.T) {
	movie := &Movie{SaveDir: t.TempDir()}
	ok, err := movie.PrepareOrganization("custom", true)
	if ok || err == nil {
		t.Fatalf("PrepareOrganization(custom) = %v, %v", ok, err)
	}
	var policyErr *InvalidPolicyError
	if !errors.As(err, &policyErr) {
		t.Fatalf("error type = %T, want *InvalidPolicyError", err)
	}
	if err.Error() != "Invalid existing file policy" {
		t.Fatalf("error = %q", err.Error())
	}
}

func TestPrepareOrganizationPreexisting(t *testing.T) {
	saveDir := t.TempDir()
	writeFile(t, filepath.Join(saveDir, TransactionPrefix+"old", "x"), []byte("x"))
	writeFile(t, filepath.Join(saveDir, OrganizeLockName), []byte("{}"))
	movie := &Movie{SaveDir: saveDir}
	if ok, err := movie.PrepareOrganization("never", false); err != nil || !ok {
		t.Fatalf("PrepareOrganization = %v, %v", ok, err)
	}
	if movie.OrganizationPreexisting == nil || *movie.OrganizationPreexisting {
		t.Fatalf("preexisting = %v, want false", movie.OrganizationPreexisting)
	}
	writeFile(t, filepath.Join(saveDir, "movie.txt"), []byte("x"))
	if ok, err := movie.PrepareOrganization("never", false); err != nil || !ok {
		t.Fatalf("cached PrepareOrganization = %v, %v", ok, err)
	}
	if movie.OrganizationPreexisting == nil || *movie.OrganizationPreexisting {
		t.Fatalf("includeAssets=false must reuse cached preexisting")
	}
	if ok, err := movie.PrepareOrganization("never", true); err != nil || !ok {
		t.Fatalf("recompute PrepareOrganization = %v, %v", ok, err)
	}
	if movie.OrganizationPreexisting == nil || !*movie.OrganizationPreexisting {
		t.Fatalf("includeAssets=true must recompute preexisting=true")
	}
	if err := os.Remove(filepath.Join(saveDir, "movie.txt")); err != nil {
		t.Fatal(err)
	}
	if ok, err := movie.PrepareOrganization("never", true); err != nil || !ok {
		t.Fatalf("recompute2 PrepareOrganization = %v, %v", ok, err)
	}
	if movie.OrganizationPreexisting == nil || *movie.OrganizationPreexisting {
		t.Fatalf("includeAssets=true must recompute preexisting=false")
	}
}

func TestPrepareOrganizationVideoPolicies(t *testing.T) {
	type testCase struct {
		name         string
		policy       string
		existingSize int
		existingTime int64
		wantOK       bool
		wantReplaced bool
		wantReason   string
		wantNewPaths bool
	}
	const sourceTime = int64(200)
	cases := []testCase{
		{"never_existing", "never", 40, 100, false, false, "existing_video", true},
		{"always_existing", "always", 40, 300, true, true, "", false},
		{"larger_replaces_smaller", "larger", 5, 300, true, true, "", false},
		{"larger_keeps_larger", "larger", 40, 100, false, false, "existing_video", true},
		{"larger_equal_keeps", "larger", 20, 100, false, false, "existing_video", true},
		{"newer_replaces_older", "newer", 40, 100, true, true, "", false},
		{"newer_keeps_newer", "newer", 5, 300, false, false, "existing_video", true},
		{"newer_equal_keeps", "newer", 5, 200, false, false, "existing_video", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			output := filepath.Join(root, "output")
			source := writeFile(t, filepath.Join(root, "incoming", "TEST-001.mp4"), []byte("01234567890123456789"))
			target := writeFile(t, filepath.Join(output, "TEST-001.mp4"), []byte(string(make([]byte, tc.existingSize))))
			if err := os.Chtimes(source, time.Unix(sourceTime, 0), time.Unix(sourceTime, 0)); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(target, time.Unix(tc.existingTime, 0), time.Unix(tc.existingTime, 0)); err != nil {
				t.Fatal(err)
			}
			movie := &Movie{Files: []string{source}, Basename: "TEST-001", SaveDir: output}
			ok, err := movie.PrepareOrganization(tc.policy, false)
			if err != nil {
				t.Fatal(err)
			}
			if ok != tc.wantOK || movie.OrganizationReplaced != tc.wantReplaced || movie.LastSkipReason != tc.wantReason {
				t.Fatalf("prepare = ok:%v replaced:%v reason:%q, want ok:%v replaced:%v reason:%q",
					ok, movie.OrganizationReplaced, movie.LastSkipReason, tc.wantOK, tc.wantReplaced, tc.wantReason)
			}
			if tc.wantNewPaths {
				if len(movie.NewPaths) != 1 || movie.NewPaths[0] != target {
					t.Fatalf("NewPaths = %v, want [%s]", movie.NewPaths, target)
				}
			}
			// prepare_organization never mutates source or target bytes.
			if got := string(readFile(t, source)); got != "01234567890123456789" {
				t.Fatalf("source changed: %q", got)
			}
			if got := len(readFile(t, target)); got != tc.existingSize {
				t.Fatalf("target size = %d, want %d", got, tc.existingSize)
			}
		})
	}
}

func TestPrepareOrganizationDifferentExtensionAndSamefile(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeFile(t, filepath.Join(root, "incoming", "TEST-006.mp4"), []byte("01234567890123456789"))
	old := writeFile(t, filepath.Join(output, "TEST-006.mkv"), []byte(string(make([]byte, 40))))
	movie := &Movie{Files: []string{source}, Basename: "TEST-006", SaveDir: output}
	ok, err := movie.PrepareOrganization("larger", false)
	if err != nil || ok {
		t.Fatalf("larger prepare = %v, %v", ok, err)
	}
	if movie.LastSkipReason != "existing_video" || len(movie.NewPaths) != 1 {
		t.Fatalf("skip state = %q %v", movie.LastSkipReason, movie.NewPaths)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatal(err)
	}
	ok, err = movie.PrepareOrganization("always", false)
	if err != nil || !ok || !movie.OrganizationReplaced {
		t.Fatalf("always prepare = %v replaced=%v err=%v", ok, movie.OrganizationReplaced, err)
	}

	// source already at the destination: samefile is never a conflict.
	sameDir := filepath.Join(root, "same")
	inPlace := writeFile(t, filepath.Join(sameDir, "TEST-007.mp4"), []byte("x"))
	sameMovie := &Movie{Files: []string{inPlace}, Basename: "TEST-007", SaveDir: sameDir}
	ok, err = sameMovie.PrepareOrganization("never", false)
	if err != nil || !ok || sameMovie.OrganizationReplaced {
		t.Fatalf("samefile prepare = %v replaced=%v err=%v", ok, sameMovie.OrganizationReplaced, err)
	}
}

func TestPrepareOrganizationRejectsNonFileConflict(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeFile(t, filepath.Join(root, "incoming", "TEST-001.mp4"), []byte("x"))
	if err := os.MkdirAll(filepath.Join(output, "TEST-001.mp4"), 0o777); err != nil {
		t.Fatal(err)
	}
	movie := &Movie{Files: []string{source}, Basename: "TEST-001", SaveDir: output}
	for _, policy := range []string{"never", "always", "larger", "newer"} {
		ok, err := movie.PrepareOrganization(policy, false)
		if ok || err == nil {
			t.Fatalf("policy %s: prepare = %v, %v", policy, ok, err)
		}
		var existsErr *FileExistsError
		if !errors.As(err, &existsErr) {
			t.Fatalf("policy %s: error type = %T", policy, err)
		}
	}
}

func TestPrepareOrganizationAssets(t *testing.T) {
	type testCase struct {
		name         string
		policy       string
		include      bool
		setup        func(t *testing.T, output string) *Movie
		wantOK       bool
		wantReason   string
		wantNewPaths bool
	}
	sourceMovie := func(output string, root string) *Movie {
		source := writeFile(t, filepath.Join(root, "incoming", "TEST-001.mp4"), []byte("video"))
		return &Movie{
			Files:      []string{source},
			Basename:   "TEST-001",
			SaveDir:    output,
			NFOFile:    filepath.Join(output, "TEST-001.nfo"),
			FanartFile: filepath.Join(output, "fanart.jpg"),
			PosterFile: filepath.Join(output, "poster.jpg"),
		}
	}
	cases := []testCase{
		{
			name: "existing_nfo", policy: "never", include: true,
			setup: func(t *testing.T, output string) *Movie {
				root := filepath.Dir(output)
				movie := sourceMovie(output, root)
				writeFile(t, movie.NFOFile, []byte("<movie/>"))
				return movie
			},
			wantOK: false, wantReason: "existing_assets", wantNewPaths: true,
		},
		{
			name: "alternate_poster_extension", policy: "never", include: true,
			setup: func(t *testing.T, output string) *Movie {
				root := filepath.Dir(output)
				movie := sourceMovie(output, root)
				writeFile(t, filepath.Join(output, "poster.PNG"), []byte("image"))
				return movie
			},
			wantOK: false, wantReason: "existing_assets", wantNewPaths: true,
		},
		{
			name: "extrafanart_image", policy: "never", include: true,
			setup: func(t *testing.T, output string) *Movie {
				root := filepath.Dir(output)
				movie := sourceMovie(output, root)
				writeFile(t, filepath.Join(output, "extrafanart", "0.webp"), []byte("image"))
				return movie
			},
			wantOK: false, wantReason: "existing_assets", wantNewPaths: true,
		},
		{
			name: "extrafanart_non_image_ignored", policy: "never", include: true,
			setup: func(t *testing.T, output string) *Movie {
				root := filepath.Dir(output)
				movie := sourceMovie(output, root)
				writeFile(t, filepath.Join(output, "extrafanart", "keep.txt"), []byte("text"))
				return movie
			},
			wantOK: true,
		},
		{
			name: "assets_ignored_when_policy_not_never", policy: "always", include: true,
			setup: func(t *testing.T, output string) *Movie {
				root := filepath.Dir(output)
				movie := sourceMovie(output, root)
				writeFile(t, movie.NFOFile, []byte("<movie/>"))
				writeFile(t, filepath.Join(output, "poster.png"), []byte("image"))
				return movie
			},
			wantOK: true,
		},
		{
			name: "assets_ignored_when_include_false", policy: "never", include: false,
			setup: func(t *testing.T, output string) *Movie {
				root := filepath.Dir(output)
				movie := sourceMovie(output, root)
				writeFile(t, movie.NFOFile, []byte("<movie/>"))
				return movie
			},
			wantOK: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			output := filepath.Join(root, "output")
			if err := os.MkdirAll(output, 0o777); err != nil {
				t.Fatal(err)
			}
			movie := tc.setup(t, output)
			ok, err := movie.PrepareOrganization(tc.policy, tc.include)
			if err != nil {
				t.Fatal(err)
			}
			if ok != tc.wantOK || movie.LastSkipReason != tc.wantReason {
				t.Fatalf("prepare = ok:%v reason:%q, want ok:%v reason:%q", ok, movie.LastSkipReason, tc.wantOK, tc.wantReason)
			}
			if tc.wantNewPaths && len(movie.NewPaths) != 1 {
				t.Fatalf("NewPaths = %v", movie.NewPaths)
			}
		})
	}
}

func TestPathNormalizationAndLogPath(t *testing.T) {
	root := t.TempDir()
	output, err := ResolveOutput(filepath.Join(root, "nested", "out"))
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(output) {
		t.Fatalf("resolved output is not absolute: %q", output)
	}
	target := filepath.Join(output, "TEST-001.mp4")
	got, err := NormalizeTarget(output, target)
	if err != nil || got != target {
		t.Fatalf("NormalizeTarget = %q, %v", got, err)
	}
	if _, err := NormalizeTarget(output, filepath.Join(output, "..", "escape.mp4")); err == nil {
		t.Fatal("expected outside target to be rejected")
	}
	if _, err := NormalizeTarget(output, filepath.Join(output, OrganizeLockName)); err == nil {
		t.Fatal("expected lock target to be rejected")
	}
	outside := writeFile(t, filepath.Join(root, "outside.mp4"), []byte("x"))
	link := filepath.Join(output, "LINK-001.mp4")
	if err := os.Symlink(outside, link); err == nil {
		if _, err := NormalizeTarget(output, link); err == nil {
			t.Fatal("expected symlink target to be rejected")
		}
	}
	relative := filepath.Join("root", "file.mp4")
	if got := LogPath(relative); got != relative {
		t.Errorf("LogPath(%q) = %q, want %q", relative, got, relative)
	}
}
