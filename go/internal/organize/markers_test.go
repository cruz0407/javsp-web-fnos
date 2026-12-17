package organize

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func writeValidPNG(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 20, 20))
	for y := 0; y < 20; y++ {
		for x := 0; x < 20; x++ {
			img.Set(x, y, color.NRGBA{R: uint8(x * 11), G: uint8(y * 11), B: 128, A: 255})
		}
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(file, img); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestManualMarkerProtection(t *testing.T) {
	folder := t.TempDir()
	poster := writeValidPNG(t, filepath.Join(folder, "poster.png"))
	fanart := writeValidPNG(t, filepath.Join(folder, "fanart.png"))

	if ManualCoverProtected(folder) || ManualFanartProtected(folder) {
		t.Fatal("markers must start absent")
	}
	if ManualPosterPreserved(folder, poster) || ManualFanartPreserved(folder, fanart) {
		t.Fatal("preservation requires markers")
	}

	writeFile(t, filepath.Join(folder, ManualCoverMarker), []byte("{}"))
	if !ManualCoverProtected(folder) {
		t.Fatal("manual cover marker not detected")
	}
	if ManualFanartProtected(folder) {
		t.Fatal("cover marker must not protect fanart")
	}
	if !ManualPosterPreserved(folder, poster) {
		t.Fatal("valid marked poster should be preserved")
	}
	if ManualFanartPreserved(folder, fanart) {
		t.Fatal("fanart without its own marker must not be preserved")
	}

	writeFile(t, filepath.Join(folder, ManualFanartMarker), []byte("{}"))
	if !ManualFanartProtected(folder) || !ManualFanartPreserved(folder, fanart) {
		t.Fatal("valid marked fanart should be preserved")
	}

	// A broken/missing image invalidates preservation even with a marker.
	broken := writeFile(t, filepath.Join(folder, "broken.png"), []byte("not an image"))
	if ManualPosterPreserved(folder, broken) || ManualFanartPreserved(folder, broken) {
		t.Fatal("broken artwork must not be preserved")
	}
	if ManualPosterPreserved(folder, filepath.Join(folder, "missing.png")) {
		t.Fatal("missing artwork must not be preserved")
	}
	// A marker that is a directory is not a regular file.
	dirMarker := t.TempDir()
	if err := os.Mkdir(filepath.Join(dirMarker, ManualCoverMarker), 0o777); err != nil {
		t.Fatal(err)
	}
	if ManualCoverProtected(dirMarker) {
		t.Fatal("directory marker must not protect")
	}
}
