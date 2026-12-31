package wire

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- tiny synthetic MP4 builder (neutral fixture, no real video) ------------

type wBitWriter struct{ bits []byte }

func (w *wBitWriter) bit(v uint64) { w.bits = append(w.bits, byte(v&1)) }
func (w *wBitWriter) bitsN(v uint64, n int) {
	for i := n - 1; i >= 0; i-- {
		w.bit((v >> uint(i)) & 1)
	}
}
func (w *wBitWriter) ue(v uint64) {
	code := v + 1
	n := 0
	for t := code; t > 0; t >>= 1 {
		n++
	}
	for i := 0; i < n-1; i++ {
		w.bit(0)
	}
	w.bitsN(code, n)
}
func (w *wBitWriter) finish() []byte {
	w.bit(1)
	for len(w.bits)%8 != 0 {
		w.bit(0)
	}
	out := make([]byte, len(w.bits)/8)
	for i, b := range w.bits {
		if b != 0 {
			out[i/8] |= 1 << uint(7-(i%8))
		}
	}
	return out
}

func wEscape(data []byte) []byte {
	out := make([]byte, 0, len(data)+4)
	zeros := 0
	for _, b := range data {
		if zeros >= 2 && b <= 3 {
			out = append(out, 3)
			zeros = 0
		}
		out = append(out, b)
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

func wBox(typ string, parts ...[]byte) []byte {
	n := 8
	for _, p := range parts {
		n += len(p)
	}
	out := make([]byte, 0, n)
	h := make([]byte, 8)
	binary.BigEndian.PutUint32(h[:4], uint32(n))
	copy(h[4:], typ)
	out = append(out, h...)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func wU32(v uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return b
}

func syntheticSPS(maxReorder int) []byte {
	w := &wBitWriter{}
	w.bitsN(100, 8) // High profile
	w.bitsN(0, 8)   // constraints
	w.bitsN(40, 8)  // level
	w.ue(0)
	w.ue(1) // chroma_format_idc
	w.ue(0)
	w.ue(0)
	w.bit(0)
	w.bit(0) // scaling matrix
	w.ue(0)
	w.ue(0)
	w.ue(0)
	w.ue(1)
	w.bit(0)
	w.ue(19)
	w.ue(14)
	w.bit(1)
	w.bit(1)
	w.bit(0)
	w.bit(1) // vui
	w.bit(0)
	w.bit(0)
	w.bit(0)
	w.bit(0)
	w.bit(0)
	w.bit(0)
	w.bit(0)
	w.bit(0)
	w.bit(1) // bitstream_restriction_flag
	w.bit(1)
	w.ue(0)
	w.ue(0)
	w.ue(0)
	w.ue(0)
	w.ue(uint64(maxReorder))
	w.ue(uint64(maxReorder + 1))
	return append([]byte{0x67}, wEscape(w.finish())...)
}

func syntheticSlice(sliceType int) []byte {
	w := &wBitWriter{}
	w.ue(0)
	w.ue(uint64(sliceType))
	return append([]byte{0x41}, wEscape(w.finish())...)
}

// syntheticMP4 builds a minimal MP4 with H.264 High SPS and the given B-frame
// reorder count, sample slice types, and optional ctts box.
func syntheticMP4(maxReorder int, withCtts bool, slices []int) []byte {
	var sampleData []byte
	var sizes []uint32
	for _, slice := range slices {
		nal := syntheticSlice(slice)
		sample := append(wU32(uint32(len(nal))), nal...)
		sampleData = append(sampleData, sample...)
		sizes = append(sizes, uint32(len(sample)))
	}
	ftyp := wBox("ftyp", []byte("isom"), wU32(0x200), []byte("isomiso2mp41"))
	mdat := wBox("mdat", sampleData)
	chunkOffset := len(ftyp) + 8
	sps := syntheticSPS(maxReorder)
	avcc := []byte{1, 100, 0, 40, 0xff, 0xe1, byte(len(sps) >> 8), byte(len(sps))}
	avcc = append(avcc, sps...)
	visual := make([]byte, 78)
	visual[7] = 1
	entry := wBox("avc1", append(visual, wBox("avcC", avcc)...))
	stsd := wBox("stsd", make([]byte, 4), wU32(1), entry)
	stts := wBox("stts", make([]byte, 4), wU32(1), wU32(uint32(len(slices))), wU32(1000))
	stsc := wBox("stsc", make([]byte, 4), wU32(1), wU32(1), wU32(uint32(len(slices))), wU32(1))
	stszParts := [][]byte{make([]byte, 4), wU32(0), wU32(uint32(len(slices)))}
	for _, s := range sizes {
		stszParts = append(stszParts, wU32(s))
	}
	stsz := wBox("stsz", stszParts...)
	stco := wBox("stco", make([]byte, 4), wU32(1), wU32(uint32(chunkOffset)))
	stblParts := [][]byte{stsd, stts}
	if withCtts {
		stblParts = append(stblParts, wBox("ctts", make([]byte, 4), wU32(1), wU32(uint32(len(slices))), wU32(0)))
	}
	stblParts = append(stblParts, stsc, stsz, stco)
	stbl := wBox("stbl", stblParts...)
	minf := wBox("minf", stbl)
	hdlrPayload := append(make([]byte, 8), []byte("vide")...)
	hdlrPayload = append(hdlrPayload, make([]byte, 12)...)
	hdlrPayload = append(hdlrPayload, 0)
	mdia := wBox("mdia", wBox("hdlr", hdlrPayload), minf)
	moov := wBox("moov", wBox("trak", mdia))
	out := append([]byte{}, ftyp...)
	out = append(out, mdat...)
	out = append(out, moov...)
	return out
}

// --- tests ------------------------------------------------------------------

func waitCompatScan(t *testing.T, client *testClient) compatResponse {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, payload := client.do(t, "GET", "/api/library/video-compatibility", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET compatibility = %d %s", resp.StatusCode, payload)
		}
		var decoded compatResponse
		if err := json.Unmarshal(payload, &decoded); err != nil {
			t.Fatalf("decode compatibility: %v body=%s", err, payload)
		}
		if !decoded.Scan.Running && decoded.Scan.Checked == decoded.Scan.Total {
			return decoded
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("compatibility scan did not finish")
	return compatResponse{}
}

type compatResponse struct {
	Summary struct {
		Total           int `json:"total"`
		Risky           int `json:"risky"`
		MissingCttsOnly int `json:"missing_ctts_only"`
		MissingPaths    int `json:"missing_paths"`
		Unsupported     int `json:"unsupported"`
	} `json:"summary"`
	Scan struct {
		Running     bool `json:"running"`
		Total       int  `json:"total"`
		Checked     int  `json:"checked"`
		Scanned     int  `json:"scanned"`
		Reused      int  `json:"reused"`
		Missing     int  `json:"missing"`
		Unsupported int  `json:"unsupported"`
		Risky       int  `json:"risky"`
	} `json:"scan"`
	Items []struct {
		FilmID      string `json:"film_id"`
		Title       string `json:"title"`
		Path        string `json:"path"`
		FileName    string `json:"file_name"`
		MissingCtts bool   `json:"missing_ctts"`
		HasBFrames  bool   `json:"has_b_frames"`
		Risk        bool   `json:"risk"`
		RiskLabel   string `json:"risk_label"`
		State       string `json:"state"`
	} `json:"items"`
}

func TestVideoCompatibilityAPIAndPermissions(t *testing.T) {
	app := newTestApp(t)
	media := t.TempDir()
	risky := filepath.Join(media, "demo-risky.mp4")
	if err := os.WriteFile(risky, syntheticMP4(2, false, []int{2, 0, 1, 0}), 0o644); err != nil {
		t.Fatal(err)
	}
	safe := filepath.Join(media, "demo-safe.mp4")
	if err := os.WriteFile(safe, syntheticMP4(2, true, []int{2, 0, 1, 0}), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Tasks.CatalogDiscoveryMany(context.Background(), []map[string]any{
		{
			"id": "film-risky", "task_type": "scrape", "status": "succeeded",
			"title": "风险影片", "input_directory": risky, "input_files": []any{risky},
			"progress": map[string]any{"metadata": map[string]any{"title": "风险影片", "dvdid": "DEMO-001"}},
		},
		{
			"id": "film-safe", "task_type": "scrape", "status": "succeeded",
			"title": "正常影片", "input_directory": safe, "input_files": []any{safe},
			"progress": map[string]any{"metadata": map[string]any{"title": "正常影片", "dvdid": "DEMO-002"}},
		},
	}); err != nil {
		t.Fatalf("seed catalog: %v", err)
	}
	if _, err := app.Server.Users.UpsertUser("compat-operator", "op-pass", "operator"); err != nil {
		t.Fatalf("create operator: %v", err)
	}
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	admin := login(t, server.URL)

	// Anonymous read is rejected before starting any scan.
	anon := &testClient{t: t, base: server.URL}
	resp, payload := anon.do(t, "GET", "/api/library/video-compatibility", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous GET = %d %s", resp.StatusCode, payload)
	}

	// Admin sees full paths and the risk verdict; summary reports 1 risky of 2.
	decoded := waitCompatScan(t, admin)
	if decoded.Summary.Total != 2 || decoded.Summary.Risky != 1 {
		t.Fatalf("admin summary = %+v", decoded.Summary)
	}
	riskyIndex, safeIndex := -1, -1
	for i := range decoded.Items {
		switch decoded.Items[i].FilmID {
		case "film-risky":
			riskyIndex = i
		case "film-safe":
			safeIndex = i
		}
	}
	if riskyIndex < 0 || safeIndex < 0 {
		t.Fatalf("items = %+v", decoded.Items)
	}
	riskyItem := decoded.Items[riskyIndex]
	safeItem := decoded.Items[safeIndex]
	if !riskyItem.Risk || !riskyItem.MissingCtts || !riskyItem.HasBFrames || riskyItem.State != "ok" {
		t.Fatalf("risky item = %+v", riskyItem)
	}
	if riskyItem.Path != risky || riskyItem.FileName != "demo-risky.mp4" {
		t.Fatalf("admin path = %+v", riskyItem)
	}
	if !strings.Contains(riskyItem.RiskLabel, "缺 ctts + B 帧") {
		t.Fatalf("risk label = %q", riskyItem.RiskLabel)
	}
	if safeItem.Risk || safeItem.MissingCtts || !safeItem.HasBFrames {
		t.Fatalf("safe item = %+v", safeItem)
	}

	// Operator can read the verdict but never sees filesystem paths or names.
	operator := loginRole(t, server.URL, "compat-operator", "op-pass")
	resp, payload = operator.do(t, "GET", "/api/library/video-compatibility", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("operator GET = %d %s", resp.StatusCode, payload)
	}
	if strings.Contains(string(payload), "demo-risky.mp4") || strings.Contains(string(payload), media) ||
		strings.Contains(string(payload), `"path"`) || strings.Contains(string(payload), `"file_name"`) {
		t.Fatalf("operator response leaked a path: %s", payload)
	}
	var operatorView compatResponse
	if err := json.Unmarshal(payload, &operatorView); err != nil {
		t.Fatal(err)
	}
	if operatorView.Summary.Risky != 1 || len(operatorView.Items) != 2 {
		t.Fatalf("operator view = %+v", operatorView)
	}

	// film_id filter returns only that film's item while keeping the global summary.
	resp, payload = admin.do(t, "GET", "/api/library/video-compatibility?film_id=film-risky", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("filter GET = %d %s", resp.StatusCode, payload)
	}
	var filtered compatResponse
	if err := json.Unmarshal(payload, &filtered); err != nil {
		t.Fatal(err)
	}
	if len(filtered.Items) != 1 || filtered.Items[0].FilmID != "film-risky" || filtered.Summary.Total != 2 {
		t.Fatalf("filtered view = %+v", filtered)
	}

	// Rescan is admin-only.
	resp, payload = operator.do(t, "POST", "/api/library/video-compatibility/rescan", map[string]any{})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(payload), "需要管理员权限") {
		t.Fatalf("operator rescan = %d %s", resp.StatusCode, payload)
	}
	resp, payload = admin.do(t, "POST", "/api/library/video-compatibility/rescan", map[string]any{"force": true})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("admin rescan = %d %s", resp.StatusCode, payload)
	}
	if !strings.Contains(string(payload), `"started":`) {
		t.Fatalf("rescan body = %s", payload)
	}
	decoded = waitCompatScan(t, admin)
	if decoded.Summary.Risky != 1 {
		t.Fatalf("rescan summary = %+v", decoded.Summary)
	}

	// The cache is persisted in SQLite (never JSON) and survives rescan.
	sqlitePath := filepath.Join(app.Options.DataDir, "video-compatibility.sqlite3")
	if info, err := os.Stat(sqlitePath); err != nil || info.Size() == 0 {
		t.Fatalf("sqlite cache missing after rescan: %v", err)
	}
	if _, err := os.Stat(filepath.Join(app.Options.DataDir, "video-compatibility.json")); !os.IsNotExist(err) {
		t.Fatalf("legacy JSON must not be written: %v", err)
	}
	db, err := sql.Open("sqlite", sqlitePath)
	if err != nil {
		t.Fatalf("open compatibility sqlite: %v", err)
	}
	defer db.Close()
	var rows int
	if err := db.QueryRow(`SELECT count(*) FROM entries`).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("sqlite entries after rescan = %d err=%v", rows, err)
	}
}
