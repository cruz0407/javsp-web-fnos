package txn

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"javsp-go/internal/organize"
)

func newMovieFixture(t *testing.T, basename string) (*crashEnv, *organize.Movie, map[string][]byte) {
	t.Helper()
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeTestFile(t, filepath.Join(root, "incoming", basename+".mp4"), []byte("new video"))
	nfo := writeTestFile(t, filepath.Join(output, "movie.nfo"), []byte("old nfo"))
	fanart := writeTestFile(t, filepath.Join(output, "fanart.jpg"), []byte("old fanart"))
	poster := writeTestFile(t, filepath.Join(output, "poster.jpg"), []byte("old poster"))
	movie := &organize.Movie{
		Files:      []string{source},
		Basename:   basename,
		SaveDir:    output,
		NFOFile:    nfo,
		FanartFile: fanart,
		PosterFile: poster,
	}
	original := map[string][]byte{
		"movie.nfo":  []byte("old nfo"),
		"fanart.jpg": []byte("old fanart"),
		"poster.jpg": []byte("old poster"),
	}
	return &crashEnv{root: root, output: output, source: source}, movie, original
}

func TestMovieTransactionRestoresAssetsWhenVideoPublicationFails(t *testing.T) {
	env, movie, original := newMovieFixture(t, "TEST-001")
	tx, err := NewMovieTransaction(movie, "always")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Enter(); err != nil {
		t.Fatal(err)
	}
	if err := tx.StageAssets(); err != nil {
		t.Fatal(err)
	}
	if !tx.Staged {
		t.Fatal("movie transaction must be marked staged")
	}
	if movie.SaveDir != filepath.Join(tx.Tx.StageDir(), "assets") {
		t.Fatalf("staged save_dir = %q", movie.SaveDir)
	}
	if movie.NFOFile != filepath.Join(tx.Tx.StageDir(), "assets", "movie.nfo") {
		t.Fatalf("staged nfo = %q", movie.NFOFile)
	}
	if movie.FanartFile != filepath.Join(env.output, "fanart.jpg") || movie.PosterFile != filepath.Join(env.output, "poster.jpg") {
		t.Fatalf("live artwork paths = %q %q", movie.FanartFile, movie.PosterFile)
	}
	writeTestFile(t, movie.NFOFile, []byte("new nfo"))
	for _, target := range []string{movie.FanartFile, movie.PosterFile} {
		if err := tx.Tx.WithImagePartial(target, func(partial string) error {
			writeTestFile(t, partial, []byte("new"))
			return tx.Tx.PublishImage(partial, target)
		}); err != nil {
			t.Fatalf("publish image %s: %v", target, err)
		}
		requireBytes(t, target, "new")
	}
	videoTarget := filepath.Join(env.output, "TEST-001.mp4")
	withLinkHook(t, func(oldname, newname string) error {
		if filepath.Clean(newname) == filepath.Clean(videoTarget) {
			return errors.New("publish failed")
		}
		return os.Link(oldname, newname)
	})
	err = tx.Organize(false, "always", true)
	if err == nil || !strings.Contains(err.Error(), "publish failed") {
		t.Fatalf("Organize error = %v", err)
	}
	var recovery *RecoveryRequiredError
	if errors.As(err, &recovery) {
		t.Fatalf("successful rollback must not require recovery: %v", err)
	}
	if closeErr := tx.Close(err); closeErr != nil {
		t.Fatalf("Close = %v", closeErr)
	}
	for name, want := range original {
		requireBytes(t, filepath.Join(env.output, name), string(want))
	}
	requireBytes(t, env.source, "new video")
	requireAbsent(t, videoTarget)
	if movie.SaveDir != env.output {
		t.Fatalf("restored save_dir = %q, want %q", movie.SaveDir, env.output)
	}
	if movie.NFOFile != filepath.Join(env.output, "movie.nfo") ||
		movie.FanartFile != filepath.Join(env.output, "fanart.jpg") ||
		movie.PosterFile != filepath.Join(env.output, "poster.jpg") {
		t.Fatalf("restored movie fields = nfo:%q fanart:%q poster:%q", movie.NFOFile, movie.FanartFile, movie.PosterFile)
	}
	requireNoTxn(t, env.output)
	requireAbsent(t, filepath.Join(env.output, OrganizeLockName))
}

func TestMovieTransactionSuccessStagesAndPublishesAssets(t *testing.T) {
	env, movie, _ := newMovieFixture(t, "TEST-002")
	tx, err := NewMovieTransaction(movie, "always")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Enter(); err != nil {
		t.Fatal(err)
	}
	if err := tx.StageAssets(); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, movie.NFOFile, []byte("new nfo"))
	for _, target := range []string{movie.FanartFile, movie.PosterFile} {
		if err := tx.Tx.WithImagePartial(target, func(partial string) error {
			writeTestFile(t, partial, []byte("new"))
			return tx.Tx.PublishImage(partial, target)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Organize(false, "always", true); err != nil {
		t.Fatal(err)
	}
	if err := tx.Close(); err != nil {
		t.Fatal(err)
	}
	videoTarget := filepath.Join(env.output, "TEST-002.mp4")
	requireBytes(t, videoTarget, "new video")
	requireAbsent(t, env.source)
	requireBytes(t, filepath.Join(env.output, "movie.nfo"), "new nfo")
	requireBytes(t, filepath.Join(env.output, "fanart.jpg"), "new")
	requireBytes(t, filepath.Join(env.output, "poster.jpg"), "new")
	if movie.NFOFile != filepath.Join(env.output, "movie.nfo") ||
		movie.FanartFile != filepath.Join(env.output, "fanart.jpg") ||
		movie.PosterFile != filepath.Join(env.output, "poster.jpg") {
		t.Fatalf("final movie fields = nfo:%q fanart:%q poster:%q", movie.NFOFile, movie.FanartFile, movie.PosterFile)
	}
	if movie.SaveDir != env.output {
		t.Fatalf("final save_dir = %q, want %q", movie.SaveDir, env.output)
	}
	if len(movie.NewPaths) != 1 || movie.NewPaths[0] != videoTarget {
		t.Fatalf("NewPaths = %v", movie.NewPaths)
	}
	requireNoTxn(t, env.output)
	requireAbsent(t, filepath.Join(env.output, OrganizeLockName))
}

func TestMovieTransactionFinalPathMapping(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	nfo := writeTestFile(t, filepath.Join(output, "nested", "movie.nfo"), []byte("old"))
	movie := &organize.Movie{
		Files:      []string{writeTestFile(t, filepath.Join(root, "incoming", "TEST-003.mp4"), []byte("new"))},
		Basename:   "TEST-003",
		SaveDir:    output,
		NFOFile:    nfo,
		FanartFile: filepath.Join(output, "fanart.jpg"),
		PosterFile: filepath.Join(output, "poster.jpg"),
	}
	tx, err := NewMovieTransaction(movie, "never")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Enter(); err != nil {
		t.Fatal(err)
	}
	if err := tx.StageAssets(); err != nil {
		t.Fatal(err)
	}
	stagedNFO := filepath.Join(tx.Tx.StageDir(), "assets", "nested", "movie.nfo")
	if movie.NFOFile != stagedNFO {
		t.Fatalf("staged nfo = %q, want %q", movie.NFOFile, stagedNFO)
	}
	got, err := tx.FinalPath(stagedNFO)
	if err != nil {
		t.Fatal(err)
	}
	if got != filepath.Join(output, "nested", "movie.nfo") {
		t.Fatalf("FinalPath(staged) = %q", got)
	}
	live := filepath.Join(output, "fanart.jpg")
	got, err = tx.FinalPath(live)
	if err != nil {
		t.Fatal(err)
	}
	if got != live {
		t.Fatalf("FinalPath(live) = %q, want %q", got, live)
	}
	if err := tx.Close(); err != nil {
		t.Fatal(err)
	}
	if movie.NFOFile != nfo || movie.SaveDir != output {
		t.Fatalf("fields not restored: nfo=%q save_dir=%q", movie.NFOFile, movie.SaveDir)
	}
}

func TestMovieTransactionStageAssetsRejectsOutsidePath(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	outside := writeTestFile(t, filepath.Join(root, "outside", "movie.nfo"), []byte("x"))
	movie := &organize.Movie{
		Files:    []string{writeTestFile(t, filepath.Join(root, "incoming", "TEST-004.mp4"), []byte("new"))},
		Basename: "TEST-004",
		SaveDir:  output,
		NFOFile:  outside,
	}
	tx, err := NewMovieTransaction(movie, "never")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Enter(); err != nil {
		t.Fatal(err)
	}
	err = tx.StageAssets()
	if err == nil || !strings.Contains(err.Error(), "路径不在输出目录内") {
		t.Fatalf("StageAssets error = %v", err)
	}
	if tx.Staged {
		t.Fatal("failed stage_assets must not mark staged")
	}
	if err := tx.Close(); err != nil {
		t.Fatal(err)
	}
	requireNoTxn(t, output)
}

func TestMovieTransactionHardlinkWithoutAssetsKeepsSource(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "output")
	source := writeTestFile(t, filepath.Join(root, "incoming", "TEST-005.mp4"), []byte("new video"))
	movie := &organize.Movie{
		Files:    []string{source},
		Basename: "TEST-005",
		SaveDir:  output,
	}
	tx, err := NewMovieTransaction(movie, "never")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Enter(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Organize(true, "never", true); err != nil {
		t.Fatal(err)
	}
	if err := tx.Close(); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(output, "TEST-005.mp4")
	same, err := sameFile(source, target)
	if err != nil || !same {
		t.Fatalf("samefile = %v, %v", same, err)
	}
	requireBytes(t, source, "new video")
	if len(movie.NewPaths) != 1 || movie.NewPaths[0] != target {
		t.Fatalf("NewPaths = %v", movie.NewPaths)
	}
	requireNoTxn(t, output)
}
