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

func TestStillDecisionStoreCorruptFileFallsBack(t *testing.T) {
	defer func() {
		ConfigureStillDecisionStore("")
		resetStillMemory()
	}()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "still-decisions.sqlite3"), []byte("not a sqlite database"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "media", "extrafanart", "01.jpg")
	writeTestJPEG(t, path, 70)
	ConfigureStillDecisionStoreForTest(dir)
	key, _ := stillKey(path)
	resetStillMemory()
	before := stillDecodeCount.Load()
	placeholder, sig, err := computeStillShared(key)
	if err != nil {
		t.Fatal(err)
	}
	if got := stillDecodeCount.Load() - before; got != 1 {
		t.Fatalf("corrupt store should fall back to one decode, got %d", got)
	}
	if sig.digest == ([32]byte{}) {
		t.Fatal("fallback decode produced empty signature")
	}
	// a second memory reset must still work (store stays disabled, in-memory
	// path unchanged)
	resetStillMemory()
	before = stillDecodeCount.Load()
	placeholder2, sig2, err := computeStillShared(key)
	if err != nil {
		t.Fatal(err)
	}
	if got := stillDecodeCount.Load() - before; got != 1 {
		t.Fatalf("disabled corrupt store should decode again, got %d", got)
	}
	if placeholder != placeholder2 || sig.digest != sig2.digest {
		t.Fatal("fallback decisions differ")
	}
}

func TestStillDecisionStoreReopenAfterDelete(t *testing.T) {
	defer func() {
		ConfigureStillDecisionStore("")
		resetStillMemory()
	}()
	dir := t.TempDir()
	path := filepath.Join(dir, "media", "extrafanart", "01.jpg")
	writeTestJPEG(t, path, 80)
	ConfigureStillDecisionStoreForTest(dir)
	key, _ := stillKey(path)
	resetStillMemory()
	if _, _, err := computeStillShared(key); err != nil {
		t.Fatal(err)
	}
	if count := stillDecisionRowCount(dir); count != 1 {
		t.Fatalf("rows = %d, want 1", count)
	}
	// simulate operator cleanup: close store, remove DB + WAL/SHM, reopen
	ConfigureStillDecisionStore("")
	for _, name := range []string{"still-decisions.sqlite3", "still-decisions.sqlite3-wal", "still-decisions.sqlite3-shm"} {
		_ = os.Remove(filepath.Join(dir, name))
	}
	ConfigureStillDecisionStoreForTest(dir)
	resetStillMemory()
	before := stillDecodeCount.Load()
	if _, _, err := computeStillShared(key); err != nil {
		t.Fatal(err)
	}
	if got := stillDecodeCount.Load() - before; got != 1 {
		t.Fatalf("after delete/reopen should decode once, got %d", got)
	}
	if count := stillDecisionRowCount(dir); count != 1 {
		t.Fatalf("rows after reopen = %d, want 1", count)
	}
}

func TestStillDecisionStoreConcurrentAccess(t *testing.T) {
	defer func() {
		ConfigureStillDecisionStore("")
		resetStillMemory()
	}()
	dir := t.TempDir()
	ConfigureStillDecisionStoreForTest(dir)
	store := currentDecisionStore()
	if store == nil || !store.ensure() {
		t.Fatal("store not usable")
	}
	var wg sync.WaitGroup
	paths := make([]string, 8)
	for i := range paths {
		paths[i] = filepath.Join(dir, "media", "extrafanart", fmt.Sprintf("%02d.jpg", i+1))
		writeTestJPEG(t, paths[i], uint8(10+i*10))
	}
	keys := make([]stillStatKey, len(paths))
	for i, path := range paths {
		key, ok := stillKey(path)
		if !ok {
			t.Fatal("stillKey failed")
		}
		keys[i] = key
	}
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for round := 0; round < 20; round++ {
				key := keys[(worker+round)%len(keys)]
				if placeholder, sig, ok := store.lookup(key); ok {
					if sig.digest == ([32]byte{}) && !sig.hasThumb {
						t.Errorf("empty lookup value")
					}
					_ = placeholder
				}
				sig := stillSignature{digest: sha256.Sum256([]byte(key.path)),
					aspect: 1.5, hasThumb: true, thumb: make([]uint8, stillDecisionThumbBytes)}
				store.store(key, false, sig)
			}
		}(worker)
	}
	wg.Wait()
	if count := stillDecisionRowCount(dir); count != len(keys) {
		t.Fatalf("rows = %d, want %d", count, len(keys))
	}
}

func TestStillDecisionStoreScaleBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("scale budget test skipped in -short")
	}
	defer func() {
		ConfigureStillDecisionStore("")
		resetStillMemory()
	}()
	dir := t.TempDir()
	ConfigureStillDecisionStoreForTest(dir)
	store := currentDecisionStore()
	if store == nil || !store.ensure() {
		t.Fatal("store not usable")
	}
	thumb := make([]uint8, stillDecisionThumbBytes)
	const rows = 10000
	for i := 0; i < rows; i++ {
		key := stillStatKey{path: filepath.Join(dir, "media", "extrafanart", fmt.Sprintf("%05d.jpg", i)),
			size: int64(i + 1), mtimeNs: int64(i + 1), ctimeNs: int64(i + 1)}
		digest := sha256.Sum256([]byte(key.path))
		store.store(key, false, stillSignature{digest: digest, aspect: 1.5, hasThumb: true, thumb: thumb})
	}
	if count := stillDecisionRowCount(dir); count != rows {
		t.Fatalf("rows = %d, want %d", count, rows)
	}
	store.close()
	var total int64
	for _, name := range []string{"still-decisions.sqlite3", "still-decisions.sqlite3-wal", "still-decisions.sqlite3-shm"} {
		if info, err := os.Stat(filepath.Join(dir, name)); err == nil {
			total += info.Size()
		}
	}
	t.Logf("10000 still decisions disk usage = %.2f MiB (limit 20000 rows pruned oldest)", float64(total)/1048576)
	if total > 64*1024*1024 {
		t.Fatalf("10000 rows use %d bytes, unexpectedly over 64 MiB", total)
	}
}

func TestStillDecisionStoreKeyVersionInvalidates(t *testing.T) {
	defer func() {
		ConfigureStillDecisionStore("")
		stillDecisionKeyVersion = "still-decisions-v1"
		resetStillMemory()
	}()
	dir := t.TempDir()
	path := filepath.Join(dir, "media", "extrafanart", "01.jpg")
	writeTestJPEG(t, path, 90)
	ConfigureStillDecisionStoreForTest(dir)
	key, ok := stillKey(path)
	if !ok {
		t.Fatal("stillKey failed")
	}
	resetStillMemory()
	if _, _, err := computeStillShared(key); err != nil {
		t.Fatal(err)
	}
	resetStillMemory()
	before := stillDecodeCount.Load()
	if _, _, err := computeStillShared(key); err != nil {
		t.Fatal(err)
	}
	if got := stillDecodeCount.Load() - before; got != 0 {
		t.Fatalf("same version should hit the persisted row, decoded %d", got)
	}
	// An algorithm bump must miss every row written by the old version.
	stillDecisionKeyVersion = "still-decisions-v2"
	resetStillMemory()
	before = stillDecodeCount.Load()
	if _, _, err := computeStillShared(key); err != nil {
		t.Fatal(err)
	}
	if got := stillDecodeCount.Load() - before; got != 1 {
		t.Fatalf("version change should re-decode once, got %d", got)
	}
}

func TestStillDecisionStoreUnopenableFallsBack(t *testing.T) {
	defer func() {
		ConfigureStillDecisionStore("")
		resetStillMemory()
	}()
	dir := t.TempDir()
	// A regular file where the data dir should be makes MkdirAll fail on every
	// platform, standing in for a read-only/unmountable data directory.
	blocked := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocked, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "media", "extrafanart", "01.jpg")
	writeTestJPEG(t, path, 100)
	ConfigureStillDecisionStoreForTest(blocked)
	key, ok := stillKey(path)
	if !ok {
		t.Fatal("stillKey failed")
	}
	resetStillMemory()
	before := stillDecodeCount.Load()
	placeholder, sig, err := computeStillShared(key)
	if err != nil {
		t.Fatal(err)
	}
	if got := stillDecodeCount.Load() - before; got != 1 {
		t.Fatalf("unopenable store should fall back to one decode, got %d", got)
	}
	if sig.digest == ([32]byte{}) || placeholder {
		t.Fatalf("fallback decision = placeholder:%v digest-zero:%v", placeholder, sig.digest == ([32]byte{}))
	}
	resetStillMemory()
	before = stillDecodeCount.Load()
	if _, _, err := computeStillShared(key); err != nil {
		t.Fatal(err)
	}
	if got := stillDecodeCount.Load() - before; got != 1 {
		t.Fatalf("failed store must stay disabled for the process, got %d decodes", got)
	}
}

func TestStillDecisionStoreKeepsPlaceholderAndDedupAcrossRestart(t *testing.T) {
	defer func() {
		ConfigureStillDecisionStore("")
		resetStillMemory()
	}()
	dir := t.TempDir()
	media := filepath.Join(dir, "media", "extrafanart")
	placeholder := filepath.Join(media, "00-placeholder.jpg")
	writeImageFile(t, placeholder, dmmPlaceholderImage(), 95)
	a := filepath.Join(media, "01.jpg")
	writeTestJPEG(t, a, 10)
	b := filepath.Join(media, "02-copy.jpg")
	data, err := os.ReadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, data, 0o644); err != nil {
		t.Fatal(err)
	}
	c := filepath.Join(media, "03.jpg")
	writeTestJPEG(t, c, 200)

	ConfigureStillDecisionStoreForTest(dir)
	resetStillMemory()
	phKey, _ := stillKey(placeholder)
	aKey, _ := stillKey(a)
	bKey, _ := stillKey(b)
	cKey, _ := stillKey(c)
	phCold, phSigCold, err := computeStillShared(phKey)
	if err != nil {
		t.Fatal(err)
	}
	if !phCold {
		t.Fatal("DMM reference still must be a placeholder")
	}
	_, aCold, _ := computeStillShared(aKey)
	_, bCold, _ := computeStillShared(bKey)
	_, cCold, _ := computeStillShared(cKey)
	if aCold.digest != bCold.digest {
		t.Fatal("byte-identical stills must share a dedup digest")
	}
	if aCold.digest == cCold.digest {
		t.Fatal("different stills must not share a digest")
	}

	// Second process: memory caches empty, every decision comes from disk.
	resetStillMemory()
	before := stillDecodeCount.Load()
	phWarm, phSigWarm, err := computeStillShared(phKey)
	if err != nil {
		t.Fatal(err)
	}
	_, aWarm, _ := computeStillShared(aKey)
	_, bWarm, _ := computeStillShared(bKey)
	_, cWarm, _ := computeStillShared(cKey)
	if got := stillDecodeCount.Load() - before; got != 0 {
		t.Fatalf("warm process re-decoded %d stills", got)
	}
	if phWarm != phCold || !bytes.Equal(phSigWarm.thumb, phSigCold.thumb) ||
		phSigWarm.digest != phSigCold.digest || phSigWarm.aspect != phSigCold.aspect {
		t.Fatal("placeholder decision changed across restart")
	}
	if aWarm.digest != aCold.digest || bWarm.digest != bCold.digest || cWarm.digest != cCold.digest {
		t.Fatal("dedup signatures changed across restart")
	}
	if aWarm.digest != bWarm.digest {
		t.Fatal("dedup digest equality lost across restart")
	}

	// Replace the placeholder with ordinary content: new stat key -> decode
	// once, new verdict false, while the old copy's persisted digest survives.
	writeTestJPEG(t, placeholder, 60)
	phKey2, ok := stillKey(placeholder)
	if !ok || phKey2 == phKey {
		t.Fatal("replaced placeholder kept the same stat key")
	}
	before = stillDecodeCount.Load()
	phNew, _, err := computeStillShared(phKey2)
	if err != nil {
		t.Fatal(err)
	}
	if got := stillDecodeCount.Load() - before; got != 1 {
		t.Fatalf("replaced file decodes = %d, want 1", got)
	}
	if phNew {
		t.Fatal("ordinary replacement still reported as placeholder")
	}
}
