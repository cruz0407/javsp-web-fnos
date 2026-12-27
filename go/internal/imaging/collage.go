package imaging

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"

	"javsp-go/internal/readtrace"
)

// Preview collage constants copied from javsp_web/local_preview.py.
const (
	MaxFrames     = 40
	FrameColumns  = 4
	FrameWidth    = 320
	FrameHeight   = 180
	HeaderHeight  = 132
	CollageWidth  = FrameColumns * FrameWidth
	CollageHeight = HeaderHeight + ((MaxFrames+FrameColumns-1)/FrameColumns)*FrameHeight
	JPEGQuality   = 85
)

var (
	canvasColor    = color.NRGBA{R: 18, G: 18, B: 18, A: 255}
	headerColor    = color.NRGBA{R: 14, G: 14, B: 14, A: 255}
	headerText     = color.NRGBA{R: 238, G: 238, B: 238, A: 255}
	headerMeta     = color.NRGBA{R: 185, G: 185, B: 185, A: 255}
	frameText      = color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	strokeColor    = color.NRGBA{R: 0, G: 0, B: 0, A: 255}
	fontCandidates = []string{
		"/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc",
		"/usr/share/fonts/opentype/noto/NotoSansCJK-Bold.ttc",
		"/usr/share/fonts/truetype/noto/NotoSansCJK-Regular.ttc",
		"/usr/share/fonts/truetype/noto/NotoSansCJK-Bold.ttc",
		"/usr/share/fonts/truetype/wqy/wqy-zenhei.ttc",
		"/usr/share/fonts/truetype/wqy/wqy-microhei.ttc",
		"/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf",
		"C:/Windows/Fonts/msyh.ttc",
		"C:/Windows/Fonts/msyhbd.ttc",
		"C:/Windows/Fonts/simhei.ttf",
		"C:/Windows/Fonts/arial.ttf",
	}
)

// previewFontCandidates is overridable for tests / custom environments.
var previewFontCandidates = append([]string(nil), fontCandidates...)

// HeaderMeta is the metadata rendered into the collage header.
type HeaderMeta struct {
	Filename      string
	SizeLabel     string
	Resolution    string
	FPSLabel      string
	VideoCodec    string
	AudioCodec    string
	DurationLabel string
}

// CollageFrame is one extracted frame and its timestamp (seconds).
type CollageFrame struct {
	Path      string
	Timestamp float64
}

// CollageSize mirrors local_preview.collage_size: (width, height, columns, rows).
func CollageSize(columns, frameCount int) (int, int, int, int) {
	if columns < 1 {
		columns = 1
	}
	if columns > MaxFrames {
		columns = MaxFrames
	}
	if frameCount < 1 {
		frameCount = 1
	}
	if frameCount > MaxFrames {
		frameCount = MaxFrames
	}
	rows := (frameCount + columns - 1) / columns
	return columns * FrameWidth, HeaderHeight + rows*FrameHeight, columns, rows
}

// DurationLabel mirrors _duration_label: HH:MM:SS with round().
func DurationLabel(seconds float64) string {
	total := PyIntRound(seconds)
	if total < 0 {
		total = 0
	}
	hours := total / 3600
	rest := total % 3600
	return fmt.Sprintf("%02d:%02d:%02d", hours, rest/60, rest%60)
}

// timestampText mirrors _timestamp -> _duration_label.
func timestampText(seconds float64) string { return DurationLabel(seconds) }

// SizeLabel mirrors local_preview._size_label.
func SizeLabel(size int64) string {
	if size < 0 {
		size = 0
	}
	value := float64(size)
	for _, unit := range []string{"B", "KB", "MB", "GB", "TB"} {
		if value < 1024 || unit == "TB" {
			switch unit {
			case "B":
				return fmt.Sprintf("%d B", int64(value))
			case "MB", "GB":
				return fmt.Sprintf("%.2f %s", value, unit)
			default:
				return fmt.Sprintf("%.1f %s", value, unit)
			}
		}
		value /= 1024
	}
	return fmt.Sprintf("%d B", size)
}

// ---------- fonts ----------

// Preview font retention (item 209 follow-up).
//
// Compose only needs the CJK font while it draws the header and timestamps;
// the parsed *opentype.Font keeps the whole font file (~19 MB for the
// candidates on NAS/Windows) alive for the rest of the process. Without
// release that buffer is the single largest steady-state holder after the
// first preview (pprof post_gc: os.ReadFile 19248kB).
//
// previewFontIdleTTL releases the font after a short idle period measured from
// the LAST finished collage. Concurrent Compose calls share one lease
// (refcount); a new lease cancels the idle timer and a stale timer can never
// drop a newer load (generation check, the same invariant as item 212's
// process lease). Nothing forces a GC per request: the font pages simply
// become unreachable and the ordinary GC/scavenger returns them in its usual
// cycle.
//
// JAVSP_PREVIEW_FONT_IDLE_SECONDS overrides the idle period at runtime (0
// disables release and keeps the previous keep-forever behaviour).
const previewFontIdleEnv = "JAVSP_PREVIEW_FONT_IDLE_SECONDS"

var (
	fontMu    sync.Mutex
	fontData  []byte
	fontTried bool
	fontErr   error
	// parsedFont is the shared immutable *opentype.Font. The font.Face itself
	// is NOT shareable: opentype.Face owns reusable rasterizer/mask/sfnt
	// buffers, so every Compose gets its own Face from the leased parsed font.
	parsedFont  *opentype.Font
	parsedTried bool
	parsedErr   error

	// Lease state, guarded by fontMu.
	fontRefs  int
	fontTimer *time.Timer
	fontEpoch uint64
	fontLoads int
	fontDrops int

	// previewFontIdleTTL is the short idle period after the last collage.
	previewFontIdleTTL = 30 * time.Second
)

// previewFontIdleSetting resolves the idle period (environment override wins).
func previewFontIdleSetting() time.Duration {
	if raw := strings.TrimSpace(os.Getenv(previewFontIdleEnv)); raw != "" {
		if seconds, err := strconv.Atoi(raw); err == nil && seconds >= 0 {
			return time.Duration(seconds) * time.Second
		}
	}
	return previewFontIdleTTL
}

// previewFontLease is one shared hold on the parsed preview font. Obtain it
// with acquirePreviewFont and always release it.
type previewFontLease struct {
	parsed *opentype.Font
}

// face returns a fresh font.Face for size from the leased parsed font (the
// bitmap fallback when no usable font exists).
func (l *previewFontLease) face(size int) font.Face {
	if l == nil || l.parsed == nil || size < 1 {
		return basicfont.Face7x13
	}
	face, err := opentype.NewFace(l.parsed, &opentype.FaceOptions{
		Size:    float64(size),
		DPI:     72,
		Hinting: font.HintingNone,
	})
	if err != nil || face == nil {
		return basicfont.Face7x13
	}
	return face
}

// release drops this hold; when the last hold ends the idle timer is armed.
func (l *previewFontLease) release() {
	if l == nil {
		return
	}
	fontMu.Lock()
	defer fontMu.Unlock()
	if fontRefs > 0 {
		fontRefs--
	}
	if fontRefs != 0 {
		return
	}
	ttl := previewFontIdleSetting()
	if ttl <= 0 {
		return
	}
	fontEpoch++
	epoch := fontEpoch
	if fontTimer != nil {
		fontTimer.Stop()
	}
	// The idle callback runs with fontMu held and drops the font only when no
	// newer lease or timer has moved the epoch in the meantime.
	fontTimer = time.AfterFunc(ttl, func() {
		fontMu.Lock()
		defer fontMu.Unlock()
		if epoch != fontEpoch || fontRefs != 0 {
			return
		}
		dropPreviewFontLocked()
		fontTimer = nil
		fontDrops++
	})
}

// acquirePreviewFont loads (or reuses) the parsed font and takes a lease.
// Concurrent callers share one load: the mutex serialises the first load and
// every later caller only increments the refcount.
func acquirePreviewFont() *previewFontLease {
	fontMu.Lock()
	defer fontMu.Unlock()
	if fontTimer != nil {
		fontTimer.Stop()
		fontTimer = nil
	}
	fontEpoch++ // invalidates callbacks captured before this lease
	parsed, err := loadParsedFontLocked()
	if err != nil {
		parsed = nil
	}
	fontRefs++
	return &previewFontLease{parsed: parsed}
}

// loadFontDataLocked must be called with fontMu held.
func loadFontDataLocked() ([]byte, error) {
	if fontTried {
		return fontData, fontErr
	}
	fontTried = true
	candidates := previewFontCandidates
	if env := os.Getenv("JAVSP_PREVIEW_FONT"); env != "" {
		candidates = append([]string{env}, candidates...)
	}
	for _, candidate := range candidates {
		data, err := readtrace.ReadFile(candidate)
		if err == nil && len(data) > 0 {
			fontData = data
			return fontData, nil
		}
	}
	fontErr = fmt.Errorf("no usable preview font found")
	return nil, fontErr
}

// loadParsedFontLocked parses the font data once; the resulting
// *opentype.Font is immutable and shared by every Face. Must be called with
// fontMu held.
func loadParsedFontLocked() (*opentype.Font, error) {
	if parsedTried {
		return parsedFont, parsedErr
	}
	parsedTried = true
	data, err := loadFontDataLocked()
	if err != nil {
		parsedErr = err
		return nil, err
	}
	parsed, parseErr := parseFontData(data)
	if parseErr != nil {
		parsedErr = parseErr
		return nil, parseErr
	}
	parsedFont = parsed
	fontLoads++
	return parsedFont, nil
}

// dropPreviewFontLocked forgets the font bytes and the parsed font so the next
// GC/scavenger can return them to the OS. fontData and the font's internal
// source slice share one backing array, so both references must go. Must be
// called with fontMu held.
func dropPreviewFontLocked() {
	fontData = nil
	fontTried = false
	fontErr = nil
	parsedFont = nil
	parsedTried = false
	parsedErr = nil
}

// resetFontCacheForTests clears cached font state and the idle timer.
func resetFontCacheForTests() {
	fontMu.Lock()
	defer fontMu.Unlock()
	if fontTimer != nil {
		fontTimer.Stop()
		fontTimer = nil
	}
	fontEpoch++
	fontRefs = 0
	fontLoads = 0
	fontDrops = 0
	dropPreviewFontLocked()
}

// faceForSize returns a fresh Face from the shared parsed font (a short-lived
// lease kept only for the call; Compose holds one lease for the whole collage
// and builds its faces from it directly).
func faceForSize(size int) font.Face {
	lease := acquirePreviewFont()
	defer lease.release()
	return lease.face(size)
}

func parseFontData(data []byte) (*opentype.Font, error) {
	// TTC (CJK collections such as NotoSansCJK) must be parsed as a collection.
	if len(data) >= 4 && string(data[:4]) == "ttcf" {
		collection, err := opentype.ParseCollection(data)
		if err != nil {
			return nil, err
		}
		if collection.NumFonts() == 0 {
			return nil, fmt.Errorf("empty font collection")
		}
		return collection.Font(0)
	}
	return opentype.Parse(data)
}

// ---------- text drawing ----------

// textWidth measures text with the given face.
func textWidth(text string, face font.Face) float64 {
	advance := font.MeasureString(face, text)
	return float64(advance) / 64.0
}

// ellipsize mirrors local_preview._ellipsize with binary search.
func ellipsize(text string, face font.Face, width int) string {
	if textWidth(text, face) <= float64(width) {
		return text
	}
	const suffix = "…"
	runes := []rune(text)
	low, high := 0, len(runes)
	for low < high {
		middle := (low + high + 1) / 2
		if textWidth(string(runes[:middle])+suffix, face) <= float64(width) {
			low = middle
		} else {
			high = middle - 1
		}
	}
	return string(runes[:low]) + suffix
}

// drawText draws text with its top-left at (x, y) (Pillow's draw.text anchor
// semantics approximated through the font ascent).
func drawText(dst *image.NRGBA, x, y int, text string, face font.Face, fill color.NRGBA) {
	if text == "" {
		return
	}
	metrics := face.Metrics()
	baseline := y + metrics.Ascent.Ceil()
	drawer := &font.Drawer{
		Dst:  dst,
		Src:  image.NewUniform(fill),
		Face: face,
		Dot:  fixed.P(x, baseline),
	}
	drawer.DrawString(text)
}

// drawTextStroke draws text with an outline (Pillow stroke_width=2).
func drawTextStroke(dst *image.NRGBA, x, y int, text string, face font.Face, fill, stroke color.NRGBA, width int) {
	if width < 1 {
		width = 1
	}
	for dy := -width; dy <= width; dy++ {
		for dx := -width; dx <= width; dx++ {
			if dx == 0 && dy == 0 {
				continue
			}
			drawText(dst, x+dx, y+dy, text, face, stroke)
		}
	}
	drawText(dst, x, y, text, face, fill)
}

// textBounds approximates PIL draw.textbbox width/height for placement.
func textBounds(text string, face font.Face) (int, int) {
	advance := font.MeasureString(face, text)
	metrics := face.Metrics()
	ascent := metrics.Ascent.Ceil()
	descent := metrics.Descent.Ceil()
	return int(advance.Ceil()), ascent + descent
}

func drawHeader(dst *image.NRGBA, meta HeaderMeta, width int, titleFace, metaFace font.Face) {
	const margin = 20
	filename := meta.Filename
	if filename == "" {
		filename = "未知文件"
	}
	title := ellipsize("档案名称: "+filename, titleFace, width-margin*2)
	drawText(dst, margin, 12, title, titleFace, headerText)

	size := meta.SizeLabel
	if size == "" {
		size = "未知"
	}
	resolution := meta.Resolution
	if resolution == "" {
		resolution = "未知"
	}
	fps := meta.FPSLabel
	if fps == "" {
		fps = "未知"
	}
	lineOne := fmt.Sprintf("档案大小: %s    解析度: %s    帧率: %s fps", size, resolution, fps)
	videoCodec := meta.VideoCodec
	if videoCodec == "" {
		videoCodec = "未知"
	}
	audioCodec := meta.AudioCodec
	if audioCodec == "" {
		audioCodec = "未知"
	}
	duration := meta.DurationLabel
	if duration == "" {
		duration = "00:00:00"
	}
	lineTwo := fmt.Sprintf("视频编码: %s    音频编码: %s    时间长度: %s", videoCodec, audioCodec, duration)
	drawText(dst, margin, 52, ellipsize(lineOne, metaFace, width-margin*2), metaFace, headerMeta)
	drawText(dst, margin, 84, ellipsize(lineTwo, metaFace, width-margin*2), metaFace, headerMeta)
}

func drawTimestamp(dst *image.NRGBA, x, y int, timestamp float64, face font.Face) {
	label := timestampText(timestamp)
	tw, th := textBounds(label, face)
	const stroke = 2
	drawTextStroke(dst, x+FrameWidth-7-tw, y+FrameHeight-7-th, label, face, frameText, strokeColor, stroke)
}

// Compose mirrors local_preview._compose: build the collage canvas, paste each
// frame into its cell (resizing to 320x180 when needed), draw timestamps, and
// write an atomic JPEG q85.
func Compose(frames []CollageFrame, meta HeaderMeta, target string, columns int) error {
	return ComposeWithFrameDone(frames, meta, target, columns, nil)
}

// ComposeWithFrameDone invokes done synchronously after the last successful
// decode and close of each path. Only private inputs may be removed.
func ComposeWithFrameDone(frames []CollageFrame, meta HeaderMeta, target string, columns int, done func(string)) error {
	frameCount := len(frames)
	if frameCount == 0 {
		frameCount = 1
	}
	// One shared lease for the whole collage; the idle timer only starts after
	// the last Compose finished (release).
	lease := acquirePreviewFont()
	defer lease.release()
	titleFace := lease.face(26)
	metaFace := lease.face(20)
	timestampFace := lease.face(19)
	width, height, cols, _ := CollageSize(columns, frameCount)
	canvas := Fill(width, height, canvasColor)
	fillRect(canvas, 0, 0, width, HeaderHeight, headerColor)
	drawHeader(canvas, meta, width, titleFace, metaFace)
	if len(frames) > MaxFrames {
		frames = frames[:MaxFrames]
	}
	var last map[string]int
	if done != nil {
		last = make(map[string]int, len(frames))
		for index, frame := range frames {
			last[frame.Path] = index
		}
	}
	for index, frame := range frames {
		x := (index % cols) * FrameWidth
		y := HeaderHeight + (index/cols)*FrameHeight
		img, err := DecodeFile(frame.Path)
		if err != nil {
			return fmt.Errorf("预览拼图帧无法读取 %s: %w", frame.Path, err)
		}
		if done != nil && last[frame.Path] == index {
			done(frame.Path)
		}
		picture := ToRGB(img)
		if picture.Bounds().Dx() != FrameWidth || picture.Bounds().Dy() != FrameHeight {
			picture = Resize(picture, FrameWidth, FrameHeight)
		}
		pasteNRGBA(canvas, x, y, picture)
		drawTimestamp(canvas, x, y, frame.Timestamp, timestampFace)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	tmp := target + "." + randomHex(8) + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	encodeErr := jpeg.Encode(f, canvas, &jpeg.Options{Quality: JPEGQuality})
	closeErr := f.Close()
	if encodeErr != nil {
		_ = os.Remove(tmp)
		return encodeErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return closeErr
	}
	if info, err := os.Stat(tmp); err != nil || info.Size() <= 0 {
		_ = os.Remove(tmp)
		return fmt.Errorf("预览图写入失败：JPEG 为空")
	}
	return os.Rename(tmp, target)
}

func fillRect(dst *image.NRGBA, x0, y0, x1, y1 int, fill color.NRGBA) {
	for y := maxInt(y0, 0); y < minInt(y1, dst.Bounds().Dy()); y++ {
		for x := maxInt(x0, 0); x < minInt(x1, dst.Bounds().Dx()); x++ {
			dst.SetNRGBA(x, y, fill)
		}
	}
}

func pasteNRGBA(dst *image.NRGBA, x, y int, src *image.NRGBA) {
	b := src.Bounds()
	for sy := 0; sy < b.Dy(); sy++ {
		dy := y + sy
		if dy < 0 || dy >= dst.Bounds().Dy() {
			continue
		}
		for sx := 0; sx < b.Dx(); sx++ {
			dx := x + sx
			if dx < 0 || dx >= dst.Bounds().Dx() {
				continue
			}
			c := src.NRGBAAt(sx, sy)
			if c.A == 255 {
				dst.SetNRGBA(dx, dy, c)
				continue
			}
			a := float64(c.A) / 255.0
			base := dst.NRGBAAt(dx, dy)
			dst.SetNRGBA(dx, dy, color.NRGBA{
				R: uint8(float64(c.R)*a + float64(base.R)*(1-a) + 0.5),
				G: uint8(float64(c.G)*a + float64(base.G)*(1-a) + 0.5),
				B: uint8(float64(c.B)*a + float64(base.B)*(1-a) + 0.5),
				A: 255,
			})
		}
	}
}

func randomHex(n int) string {
	buf := make([]byte, (n+1)/2)
	if _, err := rand.Read(buf); err != nil {
		return strings.Repeat("0", n)
	}
	return hex.EncodeToString(buf)[:n]
}
