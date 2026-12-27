package artwork

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"javsp-go/internal/imaging"
)

func TestPrivateFrameLastRead(t *testing.T) {
	t.Setenv("JAVSP_PREVIEW_EARLY_UNLINK", "1")
	dir, other := t.TempDir(), t.TempDir()
	frame := filepath.Join(dir, "001-0.jpg")
	shared := filepath.Join(other, "001-0.jpg")
	target := filepath.Join(other, "out.jpg")
	for _, path := range []string{frame, shared} {
		writeFakeFrame(path, 320, 180, 64, 72, 84)
	}
	frames := []imaging.CollageFrame{{Path: frame}, {Path: shared}, {Path: frame}}
	var s Service
	if err := imaging.Compose(frames, imaging.HeaderMeta{}, target, 3); err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.composePrivateFrames(dir, frames, imaging.HeaderMeta{}, target, 3); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("output changed")
	}
	if _, err := os.Stat(frame); !os.IsNotExist(err) {
		t.Fatal("consumed private frame retained")
	}
	if _, err := os.Stat(shared); err != nil {
		t.Fatal("other job touched")
	}
}

func TestPrivateFrameFootprint(t *testing.T) {
	t.Setenv("JAVSP_PREVIEW_EARLY_UNLINK", "1")
	dir := t.TempDir()
	frames := make([]imaging.CollageFrame, previewMaxFrames)
	var total int64
	for i := range frames {
		p := filepath.Join(dir, fmt.Sprintf("%03d-0.jpg", i+1))
		writeFakeFrame(p, 320, 180, uint8(i*5), 72, 84)
		frames[i].Path = p
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		total += info.Size()
	}
	var s Service
	target := filepath.Join(t.TempDir(), "out.jpg")
	if err := s.composePrivateFrames(dir, frames, imaging.HeaderMeta{}, target, 4); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("residual private frames")
	}
	t.Logf("logical bytes before/after compose: %d/0 (%d frames)", total, len(frames))
}

func TestPrivateFramePartialDecode(t *testing.T) {
	dir := t.TempDir()
	frames := []imaging.CollageFrame{{Path: filepath.Join(dir, "001-0.jpg")}, {Path: filepath.Join(dir, "002-0.jpg")}, {Path: filepath.Join(dir, "003-0.jpg")}}
	for _, i := range []int{0, 2} {
		writeFakeFrame(frames[i].Path, 320, 180, 64, 72, 84)
	}
	var s Service
	for _, mode := range []string{"0", "1"} {
		t.Setenv("JAVSP_PREVIEW_EARLY_UNLINK", mode)
		if err := s.composePrivateFrames(dir, frames, imaging.HeaderMeta{}, filepath.Join(dir, "out.jpg"), 3); err == nil {
			t.Fatal("expected decode error")
		}
		if _, err := os.Stat(frames[0].Path); os.IsNotExist(err) != (mode == "1") {
			t.Fatal("unexpected first frame lifetime")
		}
		if _, err := os.Stat(frames[2].Path); err != nil {
			t.Fatal("unread frame removed")
		}
	}
}
