package artwork

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"javsp-go/internal/imaging"
)

func writeTestJPEG(t *testing.T, path string, shade uint8) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.SetRGBA(x, y, color.RGBA{R: shade + uint8(x), G: shade + uint8(y), B: shade, A: 255})
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(f, img, &jpeg.Options{Quality: 80}); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func resetStillMemory() {
	placeholderCache = newStillLRU(2048)
	signatureCache = newStillLRU(512)
}

func TestStillDecisionStorePersistsAcrossMemoryReset(t *testing.T) {
	defer func() {
		ConfigureStillDecisionStore("")
		resetStillMemory()
		resetStillDecisionStats()
	}()
	dir := t.TempDir()
	path := filepath.Join(dir, "media", "extrafanart", "01.jpg")
	writeTestJPEG(t, path, 10)
	ConfigureStillDecisionStoreForTest(dir)
	resetStillMemory()
	resetStillDecisionStats()

	key, ok := stillKey(path)
	if !ok {
		t.Fatal("stillKey failed")
	}
	before := stillDecodeCount.Load()
	placeholder1, sig1, err := computeStillShared(key)
	if err != nil {
		t.Fatal(err)
	}
	if got := stillDecodeCount.Load() - before; got != 1 {
		t.Fatalf("first call decodes = %d, want 1", got)
	}
	if !sig1.hasThumb || len(sig1.thumb) != stillDecisionThumbBytes {
		t.Fatalf("signature thumb len = %d hasThumb=%v", len(sig1.thumb), sig1.hasThumb)
	}

	// simulate a process restart: memory caches are empty again
	resetStillMemory()
	before = stillDecodeCount.Load()
	placeholder2, sig2, err := computeStillShared(key)
	if err != nil {
		t.Fatal(err)
	}
	if got := stillDecodeCount.Load() - before; got != 0 {
		t.Fatalf("persisted hit re-decoded %d times", got)
	}
	if placeholder1 != placeholder2 || sig1.digest != sig2.digest ||
		sig1.aspect != sig2.aspect || !bytes.Equal(sig1.thumb, sig2.thumb) || sig1.hasThumb != sig2.hasThumb {
		t.Fatalf("persisted decision differs from fresh decode")
	}
	lookups, hits, writes := stillDecisionStats()
	if writes < 1 || hits < 1 || lookups < 1 {
		t.Fatalf("stats lookups=%d hits=%d writes=%d", lookups, hits, writes)
	}

	// replace the file content: stat vector changes -> miss -> decode again
	writeTestJPEG(t, path, 120)
	key2, ok := stillKey(path)
	if !ok {
		t.Fatal("stillKey after edit failed")
	}
	if key2 == key {
		t.Fatal("edited file kept the same stat key")
	}
	resetStillMemory()
	before = stillDecodeCount.Load()
	if _, _, err := computeStillShared(key2); err != nil {
		t.Fatal(err)
	}
	if got := stillDecodeCount.Load() - before; got != 1 {
		t.Fatalf("edited file decodes = %d, want 1", got)
	}
}

func TestStillDecisionStoreDisabledByEnv(t *testing.T) {
	defer func() {
		ConfigureStillDecisionStore("")
		resetStillMemory()
	}()
	dir := t.TempDir()
	path := filepath.Join(dir, "media", "extrafanart", "01.jpg")
	writeTestJPEG(t, path, 20)
	t.Setenv(stillDecisionsEnv, "0")
	ConfigureStillDecisionStore(dir)
	if currentDecisionStore() != nil {
		t.Fatal("JAVSP_STILL_DECISIONS=0 should disable the disk store")
	}
	key, _ := stillKey(path)
	resetStillMemory()
	before := stillDecodeCount.Load()
	_, _, _ = computeStillShared(key)
	resetStillMemory()
	_, _, _ = computeStillShared(key)
	if got := stillDecodeCount.Load() - before; got != 2 {
		t.Fatalf("disabled store decodes = %d, want 2", got)
	}
}

func TestStillDecisionStorePrunesOldRows(t *testing.T) {
	defer func() {
		ConfigureStillDecisionStore("")
		stillDecisionMaxRows = 20000
		stillDecisionPruneEvery = 156
		resetStillMemory()
	}()
	dir := t.TempDir()
	ConfigureStillDecisionStoreForTest(dir)
	stillDecisionMaxRows = 2
	stillDecisionPruneEvery = 1
	store := currentDecisionStore()
	if store == nil || !store.ensure() {
		t.Fatal("store not usable")
	}
	for i := 0; i < 5; i++ {
		path := filepath.Join(dir, "media", "extrafanart", string(rune('a'+i))+".jpg")
		writeTestJPEG(t, path, uint8(i*20))
		key, ok := stillKey(path)
		if !ok {
			t.Fatal("stillKey failed")
		}
		store.store(key, false, stillSignature{hasThumb: true, thumb: make([]uint8, stillDecisionThumbBytes)})
	}
	if count := stillDecisionRowCount(dir); count > 2 {
		t.Fatalf("row count = %d, want <= 2", count)
	}
}

func TestStillDecisionStoreCorruptThumbIsMiss(t *testing.T) {
	defer func() {
		ConfigureStillDecisionStore("")
		resetStillMemory()
	}()
	dir := t.TempDir()
	path := filepath.Join(dir, "media", "extrafanart", "01.jpg")
	writeTestJPEG(t, path, 30)
	ConfigureStillDecisionStoreForTest(dir)
	resetStillMemory()
	key, _ := stillKey(path)
	_, _, err := computeStillShared(key)
	if err != nil {
		t.Fatal(err)
	}
	store := currentDecisionStore()
	store.mu.Lock()
	_, err = store.db.Exec("UPDATE still_decisions SET thumb=? WHERE key=?", []byte{1, 2, 3}, decisionKey(key))
	store.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	resetStillMemory()
	before := stillDecodeCount.Load()
	if _, _, err := computeStillShared(key); err != nil {
		t.Fatal(err)
	}
	if got := stillDecodeCount.Load() - before; got != 1 {
		t.Fatalf("corrupt thumb should miss and decode once, got %d", got)
	}
}

func TestSeedStillDecisionFromImageMatchesCompute(t *testing.T) {
	defer func() {
		ConfigureStillDecisionStore("")
		resetStillMemory()
		resetStillDecisionStats()
	}()
	dir := t.TempDir()
	path := filepath.Join(dir, "media", "extrafanart", "01.jpg")
	writeTestJPEG(t, path, 45)
	key, ok := stillKey(path)
	if !ok {
		t.Fatal("stillKey failed")
	}
	// reference from the original read+decode path (store not configured yet)
	refPlaceholder, refSig, err := computeStill(key)
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := imaging.DecodeBytes(content)
	if err != nil {
		t.Fatal(err)
	}
	ConfigureStillDecisionStoreForTest(dir)
	if !StillDecisionsEnabled() {
		t.Fatal("store should be enabled")
	}
	if !SeedStillDecisionFromImage(path, raw, content) {
		t.Fatal("SeedStillDecisionFromImage returned false")
	}
	if count := stillDecisionRowCount(dir); count != 1 {
		t.Fatalf("rows = %d, want 1", count)
	}
	// a fresh detail request must now hit the persisted seed without decoding
	resetStillMemory()
	before := stillDecodeCount.Load()
	placeholder, sig, err := computeStillShared(key)
	if err != nil {
		t.Fatal(err)
	}
	if got := stillDecodeCount.Load() - before; got != 0 {
		t.Fatalf("seeded decision re-decoded %d times", got)
	}
	if placeholder != refPlaceholder || sig.digest != refSig.digest ||
		sig.aspect != refSig.aspect || !bytes.Equal(sig.thumb, refSig.thumb) ||
		sig.hasThumb != refSig.hasThumb {
		t.Fatalf("seeded decision differs from computeStill reference")
	}
}

func TestSeedStillDecisionRejectsNonGalleryPathAndDisabledStore(t *testing.T) {
	defer func() {
		ConfigureStillDecisionStore("")
		resetStillMemory()
	}()
	dir := t.TempDir()
	configured := filepath.Join(dir, "media", "poster.jpg")
	writeTestJPEG(t, configured, 60)
	content, err := os.ReadFile(configured)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := imaging.DecodeBytes(content)
	if err != nil {
		t.Fatal(err)
	}
	// no store configured
	if SeedStillDecisionFromImage(configured, raw, content) {
		t.Fatal("seed should be a no-op without a configured store")
	}
	ConfigureStillDecisionStoreForTest(dir)
	if SeedStillDecisionFromImage(configured, raw, content) {
		t.Fatal("seed should reject non-extrafanart paths")
	}
	if count := stillDecisionRowCount(dir); count != 0 {
		t.Fatalf("rows = %d, want 0", count)
	}
}
