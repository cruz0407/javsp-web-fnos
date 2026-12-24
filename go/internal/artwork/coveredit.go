package artwork

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/imaging"
	"javsp-go/internal/tasks"
)

// Poster crop contract from vendor/JavSP/javsp/poster_crop.py.
const (
	posterWidth         = 378
	posterStandardW     = 800
	posterStandardH     = 538
	posterMinLandscapeW = 800
	posterMaxLandscapeH = 538
)

const (
	coverManualMarker = ".javsp-manual-cover.json"
	coverBackupStem   = "poster.original"
	coverMaxBytes     = 64 * 1024 * 1024
	coverMaxPixels    = 60_000_000
	coverPreviewMaxW  = 720
	coverPreviewMaxH  = 1080
)

func posterPolicy() map[string]any {
	return map[string]any{"mode": "A", "kind": "fixed_width", "value": posterWidth}
}

func posterPadRequired(width, height int) bool {
	return width >= posterMinLandscapeW && height < posterMaxLandscapeH
}

func posterCanvasSize(width, height int) (int, int) {
	if width < 1 {
		width = 1
	}
	if height < 1 {
		height = 1
	}
	if posterPadRequired(width, height) {
		return posterStandardW, posterStandardH
	}
	return width, height
}

func posterSize(width, height int) (int, int) {
	cw, ch := posterCanvasSize(width, height)
	if cw > posterWidth {
		cw = posterWidth
	}
	return cw, ch
}

// preparePoster mirrors javsp.poster_crop.prepare_poster.
func preparePoster(src *image.NRGBA) *image.NRGBA {
	b := src.Bounds()
	width, height := b.Dx(), b.Dy()
	if !posterPadRequired(width, height) {
		return src
	}
	img := src
	if width > posterStandardW {
		scaledHeight := (height*posterStandardW + width/2) / width
		if scaledHeight < 1 {
			scaledHeight = 1
		}
		img = imaging.Resize(src, posterStandardW, scaledHeight)
		width, height = img.Bounds().Dx(), img.Bounds().Dy()
	}
	canvas := imaging.Fill(posterStandardW, posterStandardH, color.NRGBA{A: 255})
	pasteImage(canvas, (posterStandardW-width)/2, (posterStandardH-height)/2, img)
	return canvas
}

// cropPoster mirrors javsp.poster_crop.crop_poster.
func cropPoster(src *image.NRGBA) *image.NRGBA {
	prepared := preparePoster(src)
	b := prepared.Bounds()
	sourceWidth := b.Dx()
	targetWidth := sourceWidth
	if targetWidth > posterWidth {
		targetWidth = posterWidth
	}
	left := sourceWidth - targetWidth
	return cropRect(prepared, left, 0, targetWidth, b.Dy())
}

func (s *Service) mediaFolder(filmID string) string {
	sum := sha256.Sum256([]byte(filmID))
	key := hex.EncodeToString(sum[:])[:32]
	folder := s.dataPath("cover-backups", key)
	_ = os.MkdirAll(folder, 0o755)
	return folder
}

// editContext is cover_edit.context_for's result.
type editContext struct {
	TaskID string
	FilmID string
	Task   map[string]any
	Kind   string // "local" or "media"
	Poster string
	Fanart string
}

func (s *Service) coverEditContext(ctx context.Context, taskID string) (*editContext, error) {
	item := s.getFilmDetail(ctx, taskID)
	if item == nil {
		return nil, fail(404, "影片不存在")
	}
	targetID := stringOf(item["id"])
	if targetID == "" {
		targetID = taskID
	}
	if stringOf(item["task_type"]) == "copy" && pythonTruthy(item["linked_film_id"]) {
		if stringOf(item["linked_film_status"]) == "missing" {
			return nil, fail(400, "关联影片记录不存在，无法调整封面。请先恢复影片记录。")
		}
		targetID = stringOf(item["linked_film_id"])
		linked, err := s.getTaskRecord(ctx, targetID, true)
		if err != nil || linked == nil {
			return nil, fail(400, "关联影片记录不存在，无法调整封面。请先恢复影片记录。")
		}
		item = linked
	}
	kind := "local"
	if strings.HasPrefix(targetID, "media-") || stringOf(item["task_type"]) == "media" {
		kind = "media"
	}
	poster := ""
	if kind == "local" {
		poster, _ = s.getCoverPath(ctx, targetID, 0, true)
	}
	return &editContext{TaskID: taskID, FilmID: targetID, Task: item, Kind: kind, Poster: poster}, nil
}

func blockedEditReason(context *editContext) string {
	if context == nil || context.Task == nil {
		return ""
	}
	task := context.Task
	status := stringOf(task["status"])
	switch status {
	case "queued", "running":
		return "任务仍在处理中，完成后再调整封面。"
	}
	if pythonTruthy(task["image_retry_running"]) {
		return "图片正在重试，完成后可调整封面。"
	}
	if pythonTruthy(task["google_cover_search_running"]) {
		return "封面搜索正在进行，完成后可调整封面。"
	}
	if stringOf(task["task_type"]) == "scan" {
		return "后台扫描任务没有自己的封面。请打开扫描结果中的影片任务。"
	}
	return ""
}

func (s *Service) mediaCoverBytes(ctx context.Context, context *editContext) ([]byte, error) {
	if s.deps.Media == nil {
		return nil, fail(502, "媒体库封面读取失败。请在媒体服务器中确认图片可读，或改用本地刮削记录调整封面。")
	}
	content, _, err := s.deps.Media.Image(ctx, context.FilmID, "cover", 0, false)
	if err != nil {
		return nil, fail(502, "媒体库封面读取失败。请在媒体服务器中确认图片可读，或改用本地刮削记录调整封面。")
	}
	if len(content) == 0 {
		return nil, fail(404, "媒体库未返回封面图片")
	}
	return content, nil
}

func (s *Service) mediaCoverWrite(ctx context.Context, context *editContext, content []byte) error {
	if s.deps.Media == nil {
		return fail(400, "媒体库封面写入失败，可能不允许上传图片。请在媒体服务器中允许封面写入，或改用本地刮削记录调整封面。")
	}
	if err := s.deps.Media.WriteImage(ctx, context.FilmID, "cover", 0, content); err != nil {
		return fail(400, "媒体库封面写入失败，可能不允许上传图片。请在媒体服务器中允许封面写入，或改用本地刮削记录调整封面。")
	}
	return nil
}

func (s *Service) currentCoverImage(ctx context.Context, context *editContext) (*image.NRGBA, error) {
	if context.Kind == "local" {
		if context.Poster == "" || !fileExists(context.Poster) {
			return nil, fail(404, "当前没有可调整的封面，请先完成刮削或补图。")
		}
		return s.openImagePath(context.Poster)
	}
	content, err := s.mediaCoverBytes(ctx, context)
	if err != nil {
		return nil, err
	}
	return s.openImageBytes(content)
}

func (s *Service) fanartPath(ctx context.Context, context *editContext) string {
	if context.Kind != "local" {
		return ""
	}
	output := mergedOutput(context.Task)
	if value := trimmed(output["fanart_file"]); value != "" && fileExists(value) {
		return value
	}
	path, _ := s.getBackdropPath(ctx, context.FilmID)
	return path
}

func (s *Service) mediaFanartBytes(ctx context.Context, context *editContext) ([]byte, error) {
	if s.deps.Media == nil {
		return nil, fail(502, "媒体库横版主图读取失败。")
	}
	content, _, err := s.deps.Media.Image(ctx, context.FilmID, "fanart", 0, false)
	if err != nil {
		return nil, fail(502, "媒体库横版主图读取失败。")
	}
	if len(content) == 0 {
		return nil, fail(404, "媒体库没有可用的横版主图。")
	}
	return content, nil
}

func (s *Service) mediaFanartWrite(ctx context.Context, context *editContext, content []byte) error {
	if s.deps.Media == nil {
		return fail(400, "媒体库横版主图写入失败，可能不允许上传图片。请在媒体服务器中允许背景图写入，或改用本地刮削记录调整。")
	}
	if err := s.deps.Media.WriteImage(ctx, context.FilmID, "fanart", 0, content); err != nil {
		return fail(400, "媒体库横版主图写入失败，可能不允许上传图片。请在媒体服务器中允许背景图写入，或改用本地刮削记录调整。")
	}
	return nil
}

func (s *Service) fanartBytes(ctx context.Context, context *editContext) ([]byte, error) {
	if context.Kind == "media" {
		return s.mediaFanartBytes(ctx, context)
	}
	path := context.Fanart
	if path == "" {
		path = s.fanartPath(ctx, context)
	}
	if path == "" || !fileExists(path) {
		return nil, fail(404, "当前没有可用的横版主图，请先完成刮削或补图。")
	}
	return s.imageBytes(path)
}

func (s *Service) editingImage(ctx context.Context, context *editContext, source string) (*image.NRGBA, error) {
	if source == "fanart" {
		content, err := s.fanartBytes(ctx, context)
		if err != nil {
			return nil, err
		}
		img, err := s.openImageBytes(content)
		if err != nil {
			return nil, err
		}
		return preparePoster(img), nil
	}
	img, err := s.currentCoverImage(ctx, context)
	if err != nil {
		return nil, err
	}
	return preparePoster(img), nil
}

// prepared mirrors cover_edit.prepared: the editing canvas (short landscapes
// get the black 800x538 pad once) encoded as JPEG q92.
func (s *Service) prepared(ctx context.Context, context *editContext, source string) ([]byte, string, error) {
	img, err := s.editingImage(ctx, context, source)
	if err != nil {
		return nil, "", err
	}
	out, err := encodeJPEG(img, 92, 0, 0)
	if err != nil {
		return nil, "", fail(400, "封面调整失败："+err.Error())
	}
	return out, "image/jpeg", nil
}

func (s *Service) fanartAvailable(ctx context.Context, context *editContext) bool {
	if context.Kind == "local" {
		path := context.Fanart
		if path == "" {
			path = s.fanartPath(ctx, context)
		}
		return path != "" && fileExists(path)
	}
	_, err := s.fanartBytes(ctx, context)
	return err == nil
}

// quotePath mirrors urllib.parse.quote(value, safe=”).
func quotePath(value string) string {
	encoded := url.PathEscape(value)
	// PathEscape leaves '+' and some sub-delims unescaped; Python quote(safe='')
	// escapes everything except A-Z a-z 0-9 _ . - ~.
	var b strings.Builder
	for i := 0; i < len(encoded); i++ {
		c := encoded[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '.' || c == '-' || c == '~' || c == '%' {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

func (s *Service) preparedURL(filmID, updatedAt, source string) string {
	encoded := quotePath(filmID)
	version := quotePath(updatedAt)
	out := "/api/tasks/" + encoded + "/cover/edit/prepared?source=" + source
	if version != "" {
		out += "&v=" + version
	}
	return out
}

func (s *Service) editURLs(filmID, updatedAt, source string) *httpsrv.OrderedMap {
	encoded := quotePath(filmID)
	version := quotePath(updatedAt)
	suffix := ""
	if version != "" {
		suffix = "?v=" + version
	}
	var cover, original string
	if source == "fanart" {
		cover = "/api/tasks/" + encoded + "/backdrop"
		original = "/api/tasks/" + encoded + "/cover/edit/original?source=fanart"
	} else {
		cover = "/api/tasks/" + encoded + "/cover/0"
		original = "/api/tasks/" + encoded + "/cover/edit/original"
	}
	// Match the frontend artwork helper's fixed parameter order (v first, then
	// thumbnail=true) so the editor thumbnail shares the film detail's browser
	// cache entry instead of differing only by query order.
	thumbnail := cover
	if version != "" {
		if strings.Contains(thumbnail, "?") {
			thumbnail += "&v=" + version
		} else {
			thumbnail += "?v=" + version
		}
	}
	if strings.Contains(thumbnail, "?") {
		thumbnail += "&thumbnail=true"
	} else {
		thumbnail += "?thumbnail=true"
	}
	originalOut := original
	if version != "" {
		if strings.Contains(originalOut, "?") {
			originalOut += "&"
		} else {
			originalOut += "?"
		}
		originalOut += "v=" + version
	}
	return httpsrv.NewOrderedMap().
		Set("cover", cover+suffix).
		Set("thumbnail", thumbnail).
		Set("original", originalOut)
}

func markerPublic(marker map[string]any) *httpsrv.OrderedMap {
	if len(marker) == 0 {
		return nil
	}
	return httpsrv.NewOrderedMap().
		Set("enabled", true).
		Set("edited_at", stringOf(marker["edited_at"])).
		Set("backup", stringOf(marker["backup"])).
		Set("poster", stringOf(marker["poster"])).
		Set("original_poster", stringOf(marker["original_poster"])).
		Set("width", intOf(marker["width"], 0)).
		Set("height", intOf(marker["height"], 0)).
		Set("original_width", intOf(marker["original_width"], 0)).
		Set("original_height", intOf(marker["original_height"], 0)).
		Set("source_width", intOf(marker["source_width"], 0)).
		Set("source_height", intOf(marker["source_height"], 0)).
		Set("source", trimmedOr(marker["source"], "web"))
}

func readMarkerAt(folder, name string) map[string]any {
	return readJSONMapStrict(filepath.Join(folder, name))
}

func (s *Service) writeMarkerAt(folder, name string, value map[string]any, prefix, failMessage string) error {
	err := writeJSONPretty(filepath.Join(folder, name), value, prefix, true)
	if err != nil {
		return fail(400, failMessage+err.Error())
	}
	return nil
}

func safeChild(folder, name string) (string, error) {
	base := filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	candidate := filepath.Join(folder, base)
	absFolder, err := filepath.Abs(folder)
	if err != nil {
		return "", fail(400, "封面目录不可访问："+err.Error())
	}
	absCandidate, err := filepath.Abs(candidate)
	if err != nil {
		return "", fail(400, "封面目录不可访问："+err.Error())
	}
	if filepath.Dir(absCandidate) != absFolder {
		return "", fail(400, "封面备份路径无效")
	}
	return candidate, nil
}

func (s *Service) backupPath(folder string, marker map[string]any) string {
	name := stringOf(marker["backup"])
	if name == "" {
		return ""
	}
	path, err := safeChild(folder, name)
	if err != nil {
		return ""
	}
	if fileExists(path) {
		return path
	}
	return ""
}

func (s *Service) imageBytes(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fail(400, "封面文件读取失败："+err.Error())
	}
	if info.Size() > coverMaxBytes {
		return nil, fail(400, "封面文件超过 64 MB，无法处理")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fail(400, "封面文件读取失败："+err.Error())
	}
	return data, nil
}

func (s *Service) openImagePath(path string) (*image.NRGBA, error) {
	data, err := s.imageBytes(path)
	if err != nil {
		return nil, err
	}
	return s.openImageBytes(data)
}

// openImageBytes mirrors cover_edit._open_image.
func (s *Service) openImageBytes(data []byte) (*image.NRGBA, error) {
	cfg, _, err := imaging.DecodeConfigBytes(data)
	if err != nil {
		return nil, fail(400, "封面不是可识别的图片，请先重新下载或恢复原图")
	}
	if cfg.Width*cfg.Height > coverMaxPixels {
		return nil, fail(400, "封面像素过大，无法安全处理")
	}
	img, err := imaging.DecodeBytes(data)
	if err != nil {
		return nil, fail(400, "封面不是可识别的图片，请先重新下载或恢复原图")
	}
	img = imaging.AutoOrient(img, data)
	return imaging.ToRGB(img), nil
}

func (s *Service) imageSize(path string) (int, int, error) {
	img, err := s.openImagePath(path)
	if err != nil {
		return 0, 0, err
	}
	b := img.Bounds()
	return b.Dx(), b.Dy(), nil
}

func strictFloat(value any) (float64, bool) {
	switch t := value.(type) {
	case json.Number:
		f, err := t.Float64()
		return f, err == nil
	case float64:
		return t, true
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		return f, err == nil
	case nil:
		return 0, true
	}
	return 0, false
}

func defaultCrop(width, height int) map[string]any {
	if width < 1 {
		width = 1
	}
	if height < 1 {
		height = 1
	}
	canvasW, canvasH := posterCanvasSize(width, height)
	targetW, targetH := posterSize(width, height)
	left := canvasW - targetW
	top := (canvasH - targetH) / 2
	return map[string]any{
		"x":      float64(left) / float64(canvasW),
		"y":      float64(top) / float64(canvasH),
		"width":  float64(targetW) / float64(canvasW),
		"height": float64(targetH) / float64(canvasH),
	}
}

func normalizeCropMap(crop map[string]any, width, height int) (map[string]float64, error) {
	if crop == nil {
		d := defaultCrop(width, height)
		return map[string]float64{"x": d["x"].(float64), "y": d["y"].(float64), "width": d["width"].(float64), "height": d["height"].(float64)}, nil
	}
	x, okX := strictFloat(crop["x"])
	y, okY := strictFloat(crop["y"])
	bw, okW := strictFloat(crop["width"])
	bh, okH := strictFloat(crop["height"])
	if !okX || !okY || !okW || !okH {
		return nil, fail(400, "裁剪框参数无效")
	}
	if math.IsNaN(x) || math.IsNaN(y) || math.IsNaN(bw) || math.IsNaN(bh) || math.IsInf(x, 0) || math.IsInf(y, 0) || math.IsInf(bw, 0) || math.IsInf(bh, 0) {
		return nil, fail(400, "裁剪框参数无效")
	}
	if bw <= 0 || bh <= 0 {
		return nil, fail(400, "裁剪框尺寸必须大于 0")
	}
	x = math.Min(math.Max(x, 0.0), 0.999)
	y = math.Min(math.Max(y, 0.0), 0.999)
	bw = math.Min(math.Max(bw, 0.001), 1.0-x)
	bh = math.Min(math.Max(bh, 0.001), 1.0-y)
	return map[string]float64{"x": x, "y": y, "width": bw, "height": bh}, nil
}

func cropImageRect(img *image.NRGBA, crop map[string]any) (*image.NRGBA, error) {
	b := img.Bounds()
	width, height := b.Dx(), b.Dy()
	value, err := normalizeCropMap(crop, width, height)
	if err != nil {
		return nil, err
	}
	left := imaging.PyIntRound(value["x"] * float64(width))
	top := imaging.PyIntRound(value["y"] * float64(height))
	reqW := imaging.PyIntRound(value["width"] * float64(width))
	if reqW < 1 {
		reqW = 1
	}
	reqH := imaging.PyIntRound(value["height"] * float64(height))
	if reqH < 1 {
		reqH = 1
	}
	if left+reqW > width {
		left = width - reqW
		if left < 0 {
			left = 0
		}
	}
	if top+reqH > height {
		top = height - reqH
		if top < 0 {
			top = 0
		}
	}
	cropW := clampInt(reqW, 1, width)
	cropH := clampInt(reqH, 1, height)
	left = clampInt(left, 0, width-cropW)
	top = clampInt(top, 0, height-cropH)
	return cropRect(img, left, top, cropW, cropH), nil
}

func rotateImage(img *image.NRGBA, rotation int) (*image.NRGBA, error) {
	value := rotation % 360
	if value < 0 {
		value += 360
	}
	if value%90 != 0 {
		return nil, fail(400, "旋转角度必须为 90° 的整数倍")
	}
	if value == 0 {
		return img, nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	switch value {
	case 90:
		return rotate90Clockwise(img), nil
	case 180:
		out := imaging.Fill(w, h, color.NRGBA{A: 255})
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				out.SetNRGBA(x, y, img.NRGBAAt(b.Min.X+w-1-x, b.Min.Y+h-1-y))
			}
		}
		return out, nil
	case 270:
		return rotate90CounterClockwise(img), nil
	}
	return img, nil
}

func rotate90Clockwise(src *image.NRGBA) *image.NRGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	out := imaging.Fill(h, w, color.NRGBA{A: 255})
	for y := 0; y < w; y++ {
		for x := 0; x < h; x++ {
			out.SetNRGBA(x, y, src.NRGBAAt(b.Min.X+y, b.Min.Y+h-1-x))
		}
	}
	return out
}

func rotate90CounterClockwise(src *image.NRGBA) *image.NRGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	out := imaging.Fill(h, w, color.NRGBA{A: 255})
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			// dst dimensions: width=h, height=w; dst(x,y)=src(w-1-y, x)
		}
	}
	for y := 0; y < w; y++ {
		for x := 0; x < h; x++ {
			out.SetNRGBA(x, y, src.NRGBAAt(b.Min.X+w-1-y, b.Min.Y+x))
		}
	}
	return out
}

func cropRect(src *image.NRGBA, left, top, width, height int) *image.NRGBA {
	out := imaging.Fill(width, height, color.NRGBA{A: 255})
	b := src.Bounds()
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			sx, sy := b.Min.X+left+x, b.Min.Y+top+y
			if sx >= b.Min.X && sx < b.Max.X && sy >= b.Min.Y && sy < b.Max.Y {
				out.SetNRGBA(x, y, src.NRGBAAt(sx, sy))
			}
		}
	}
	return out
}

func transformCoverImage(img *image.NRGBA, rotation int, crop map[string]any) (*image.NRGBA, error) {
	rotated, err := rotateImage(img, rotation)
	if err != nil {
		return nil, err
	}
	return cropImageRect(rotated, crop)
}

func encodeJPEG(img *image.NRGBA, quality int, maxW, maxH int) ([]byte, error) {
	value := image.Image(img)
	if maxW > 0 && maxH > 0 {
		value = imaging.Thumbnail(value, maxW, maxH)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, imaging.ToRGB(value), &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func previewPayload(img *image.NRGBA) (*httpsrv.OrderedMap, error) {
	content, err := encodeJPEG(img, 85, coverPreviewMaxW, coverPreviewMaxH)
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	return httpsrv.NewOrderedMap().
		Set("preview", "data:image/jpeg;base64,"+base64.StdEncoding.EncodeToString(content)).
		Set("width", b.Dx()).
		Set("height", b.Dy()), nil
}

func rotationMod360(rotation int) int {
	value := rotation % 360
	if value < 0 {
		value += 360
	}
	return value
}

// coverEditInfo mirrors cover_edit.info (poster source).
func (s *Service) coverEditInfo(ctx context.Context, context *editContext, editable *bool, reason string) *httpsrv.OrderedMap {
	task := context.Task
	var folder string
	var marker map[string]any
	var sourceSize [2]int
	var currentSize [2]int
	var currentBytes int64
	sourceLabel := "本地文件"
	if context.Kind == "local" {
		poster := context.Poster
		if poster == "" {
			return httpsrv.NewOrderedMap().
				Set("editable", false).
				Set("reason", "当前没有可调整的封面，请先完成刮削或补图。").
				Set("film_id", context.FilmID).
				Set("source", "local").
				Set("manual", false).
				Set("backup", false).
				Set("urls", s.editURLs(context.FilmID, "", "poster")).
				Set("edit_source", "poster").
				Set("fanart_available", s.fanartAvailable(ctx, context))
		}
		folder = filepath.Dir(poster)
		if isSymlink(poster) {
			return httpsrv.NewOrderedMap().
				Set("editable", false).
				Set("reason", "封面文件是符号链接，已拒绝访问。").
				Set("film_id", context.FilmID).
				Set("source", "local").
				Set("manual", manualCoverProtected(folder)).
				Set("backup", false).
				Set("urls", s.editURLs(context.FilmID, "", "poster")).
				Set("path", poster)
		}
		w, h, err := s.imageSize(poster)
		if err != nil {
			return httpsrv.NewOrderedMap().
				Set("editable", false).
				Set("reason", err.Error()).
				Set("film_id", context.FilmID).
				Set("source", "local").
				Set("manual", manualCoverProtected(folder)).
				Set("backup", false).
				Set("urls", s.editURLs(context.FilmID, "", "poster")).
				Set("path", poster)
		}
		sourceSize = [2]int{w, h}
		cw, ch := posterCanvasSize(w, h)
		currentSize = [2]int{cw, ch}
		if info, err := os.Stat(poster); err == nil {
			currentBytes = info.Size()
		}
		marker = readMarkerAt(folder, coverManualMarker)
	} else {
		folder = s.mediaFolder(context.FilmID)
		marker = readMarkerAt(folder, coverManualMarker)
		sourceLabel = "媒体服务器"
		data, err := s.mediaCoverBytes(ctx, context)
		if err == nil {
			img, decodeErr := s.openImageBytes(data)
			if decodeErr != nil {
				err = decodeErr
			} else {
				b := img.Bounds()
				sourceSize = [2]int{b.Dx(), b.Dy()}
				cw, ch := posterCanvasSize(b.Dx(), b.Dy())
				currentSize = [2]int{cw, ch}
				currentBytes = int64(len(data))
			}
		}
		if err != nil {
			backup := s.backupPath(folder, marker)
			return httpsrv.NewOrderedMap().
				Set("editable", false).
				Set("reason", err.Error()).
				Set("film_id", context.FilmID).
				Set("source", "media").
				Set("manual", len(marker) > 0).
				Set("backup", backup != "").
				Set("urls", s.editURLs(context.FilmID, "", "poster"))
		}
	}
	backup := s.backupPath(folder, marker)
	originalSize := sourceSize
	if backup != "" {
		if w, h, err := s.imageSize(backup); err == nil {
			originalSize = [2]int{w, h}
		}
	}
	blocked := reason
	if blocked == "" {
		blocked = blockedEditReason(context)
	}
	writable, writableReason := folderWritable(folder)
	if blocked == "" && !writable {
		blocked = writableReason
	}
	updatedAt := s.canonicalArtworkVersion(ctx, context.FilmID, task)
	urls := s.editURLs(context.FilmID, updatedAt, "poster")
	if currentSize != sourceSize {
		urls.Set("edit", s.preparedURL(context.FilmID, updatedAt, "poster"))
	}
	isEditable := blocked == ""
	if editable != nil {
		isEditable = *editable
	}
	policy := posterPolicy()
	result := httpsrv.NewOrderedMap().
		Set("editable", isEditable).
		Set("reason", blocked).
		Set("film_id", context.FilmID).
		Set("source", context.Kind).
		Set("source_label", sourceLabel).
		Set("manual", len(marker) > 0).
		Set("backup", backup != "").
		Set("backup_missing", len(marker) > 0 && backup == "").
		Set("width", currentSize[0]).
		Set("height", currentSize[1]).
		Set("original_width", originalSize[0]).
		Set("original_height", originalSize[1]).
		Set("bytes", currentBytes).
		Set("urls", urls).
		Set("updated_at", updatedAt).
		Set("edit_source", "poster").
		Set("fanart_available", s.fanartAvailable(ctx, context)).
		Set("target_mode", policy["kind"]).
		Set("target_value", policy["value"]).
		Set("manual_cover", markerPublic(marker))
	if context.Kind == "local" && context.Poster != "" {
		result.Set("path", context.Poster)
	}
	return result
}

func manualCoverProtected(folder string) bool {
	return fileExists(filepath.Join(folder, coverManualMarker))
}

func isSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// coverEditPreview mirrors cover_edit.preview.
func (s *Service) coverEditPreview(ctx context.Context, context *editContext, rotation int, crop map[string]any, source string) (*httpsrv.OrderedMap, error) {
	if err := s.ensureCoverEditable(ctx, context, source); err != nil {
		return nil, err
	}
	img, err := s.editingImage(ctx, context, source)
	if err != nil {
		return nil, err
	}
	transformed, err := transformCoverImage(img, rotation, crop)
	if err != nil {
		return nil, err
	}
	payload, err := previewPayload(transformed)
	if err != nil {
		return nil, fail(400, "封面调整失败："+err.Error())
	}
	sourceOut := "poster"
	if source == "fanart" {
		sourceOut = "fanart"
	}
	var cropOut any
	if crop != nil {
		cropOut = crop
	}
	payload.Set("rotation", rotationMod360(rotation)).
		Set("crop", cropOut).
		Set("source", sourceOut)
	return payload, nil
}

func (s *Service) ensureCoverEditable(ctx context.Context, context *editContext, source string) error {
	if blocked := blockedEditReason(context); blocked != "" {
		return fail(400, blocked)
	}
	if context.Kind == "local" {
		poster := context.Poster
		if poster == "" {
			return fail(404, "当前没有可调整的封面，请先完成刮削或补图。")
		}
		folder := filepath.Dir(poster)
		if source == "fanart" && !fileExists(poster) {
			path := s.fanartPath(ctx, context)
			if path == "" {
				return fail(404, "当前没有可用的横版主图，请先完成刮削或补图。")
			}
			folder = filepath.Dir(path)
		}
		if fileExists(poster) && isSymlink(poster) {
			return fail(403, "封面文件是符号链接，已拒绝写入。")
		}
		if writable, reason := folderWritable(folder); !writable {
			return fail(403, reason)
		}
		return nil
	}
	if writable, reason := folderWritable(s.mediaFolder(context.FilmID)); !writable {
		return fail(403, reason)
	}
	return nil
}

func (s *Service) localOutputs(marker map[string]any, poster string) (string, string, bool) {
	folder := filepath.Dir(poster)
	if len(marker) > 0 {
		name := stringOf(marker["poster"])
		if name == "" {
			name = filepath.Base(poster)
		}
		output, err := safeChild(folder, name)
		if err != nil {
			output = poster
		}
		originalName := stringOf(marker["original_poster"])
		if originalName == "" {
			originalName = filepath.Base(output)
		}
		return output, originalName, pythonTruthy(marker["created_output"])
	}
	ext := strings.ToLower(filepath.Ext(poster))
	if ext == ".jpg" || ext == ".jpeg" {
		return poster, filepath.Base(poster), false
	}
	return strings.TrimSuffix(poster, filepath.Ext(poster)) + ".jpg", filepath.Base(poster), true
}

func copyFile2(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

func (s *Service) backupForSave(folder, poster string, marker map[string]any, fanart bool) (string, map[string]any, error) {
	if len(marker) > 0 {
		backup, err := safeChild(folder, stringOf(marker["backup"]))
		if err != nil {
			return "", nil, err
		}
		if fanart {
			if !fileExists(backup) {
				return "", nil, fail(409, "原图备份丢失，无法继续编辑。请先恢复原图或重新刮削。")
			}
			return backup, marker, nil
		}
		if fileExists(backup) {
			return backup, marker, nil
		}
		if !fileExists(poster) {
			return "", nil, fail(409, "原图备份和当前海报都不可用，无法编辑。请先重新刮削封面。")
		}
		suffix := strings.ToLower(filepath.Ext(poster))
		if !imageExtensions[suffix] {
			suffix = ".jpg"
		}
		backup = filepath.Join(folder, coverBackupStem+suffix)
		if fileExists(backup) {
			backup = filepath.Join(folder, coverBackupStem+"-"+randomHex(4)+suffix)
		}
		if err := copyFile2(poster, backup); err != nil {
			return "", nil, fail(400, "原图备份重建失败："+err.Error()+"。请检查媒体目录挂载读写权限。")
		}
		updated := deepCopyMap(marker)
		updated["backup"] = filepath.Base(backup)
		updated["backup_rebuilt"] = true
		return backup, updated, nil
	}
	suffix := strings.ToLower(filepath.Ext(poster))
	if !imageExtensions[suffix] {
		suffix = ".jpg"
	}
	stem := coverBackupStem
	if fanart {
		stem = fanartBackupStem
	}
	backup := filepath.Join(folder, stem+suffix)
	if fileExists(backup) {
		backup = filepath.Join(folder, stem+"-"+randomHex(4)+suffix)
	}
	if err := copyFile2(poster, backup); err != nil {
		msg := "原图备份失败："
		if fanart {
			msg = "原图备份失败："
			return "", nil, fail(400, msg+err.Error()+"。请检查媒体目录挂载读写权限。")
		}
		return "", nil, fail(400, msg+err.Error()+"。请检查媒体目录挂载读写权限。")
	}
	return backup, map[string]any{}, nil
}

func (s *Service) taskIdentity(task map[string]any) string {
	metadata := mapValue(mapValue(task, "progress"), "metadata")
	if metadata == nil {
		return ""
	}
	value := strings.TrimSpace(stringOf(metadata["dvdid"]))
	if value == "" {
		value = strings.TrimSpace(stringOf(metadata["cid"]))
	}
	return value
}

// applyCoverRecords mirrors cover_edit._apply_records.
func (s *Service) applyCoverRecords(ctx context.Context, filmID, poster string, marker map[string]any) (string, error) {
	timestamp := nowISO()
	var manual any
	if len(marker) > 0 {
		manual = markerPublic(marker)
	}
	mutate := func(item map[string]any) {
		item["cover_count"] = 1
		item["updated_at"] = timestamp
		item["artwork_version"] = timestamp
		output := mapValue(item, "image_output")
		output = deepCopyMap(output)
		if output == nil {
			output = map[string]any{}
		}
		output["poster_file"] = poster
		output["save_dir"] = filepath.Dir(poster)
		item["image_output"] = output
		override := mapValue(item, "artwork_override")
		override = deepCopyMap(override)
		if override == nil {
			override = map[string]any{}
		}
		override["cover"] = []any{poster}
		item["artwork_override"] = override
		if manual != nil {
			item["manual_cover"] = manual
		} else {
			delete(item, "manual_cover")
		}
	}
	if raw, err := s.getTaskRecord(ctx, filmID, true); err == nil && raw != nil {
		mutate(raw)
		if s.deps.Tasks != nil {
			if err := s.deps.Tasks.Upsert(ctx, mapToTask(raw)); err != nil {
				return "", fail(500, "影片记录保存失败："+err.Error())
			}
		}
		return trimmedOr(raw["updated_at"], timestamp), nil
	}
	item := s.catalogArtworkRecord(ctx, filmID)
	if item == nil {
		return "", fail(404, "影片记录不存在，无法保存封面。")
	}
	mutate(item)
	if s.deps.Tasks != nil {
		if _, err := s.deps.Tasks.CatalogDiscoveryMany(ctx, []map[string]any{item}); err != nil {
			return "", fail(500, "影片记录保存失败："+err.Error())
		}
	}
	return trimmedOr(item["updated_at"], timestamp), nil
}

func fileSnapshot(path string) ([]byte, bool) {
	if !fileExists(path) {
		return nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, true
	}
	return data, true
}

func restoreOutput(path string, content []byte, existed bool) {
	if !existed {
		_ = os.Remove(path)
		return
	}
	_ = atomicWriteBytes(path, content, ".javsp-cover-", filepath.Ext(path))
}

// coverEditSave mirrors cover_edit.save.
func (s *Service) coverEditSave(ctx context.Context, context *editContext, rotation int, crop map[string]any, source string) (*httpsrv.OrderedMap, error) {
	if err := s.ensureCoverEditable(ctx, context, source); err != nil {
		return nil, err
	}
	img, err := s.editingImage(ctx, context, source)
	if err != nil {
		return nil, err
	}
	transformed, err := transformCoverImage(img, rotation, crop)
	if err != nil {
		return nil, err
	}
	outputBytes, err := encodeJPEG(transformed, 92, 0, 0)
	if err != nil {
		return nil, fail(400, "封面调整失败："+err.Error())
	}
	sourceValue := "web"
	if source == "fanart" {
		sourceValue = "fanart"
	}
	if context.Kind == "media" {
		folder := s.mediaFolder(context.FilmID)
		marker := readMarkerAt(folder, coverManualMarker)
		var backup string
		if len(marker) > 0 {
			backup = s.backupPath(folder, marker)
			if backup == "" {
				return nil, fail(409, "原图备份丢失，无法继续编辑。请先检查媒体库封面备份目录。")
			}
		} else {
			backup = filepath.Join(folder, coverBackupStem+".jpg")
			if fileExists(backup) {
				backup = filepath.Join(folder, coverBackupStem+"-"+randomHex(4)+".jpg")
			}
			original, err := s.mediaCoverBytes(ctx, context)
			if err != nil {
				return nil, err
			}
			if err := atomicWriteBytes(backup, original, ".javsp-cover-", filepath.Ext(backup)); err != nil {
				return nil, fail(400, "封面写入失败："+err.Error()+"。请检查媒体目录挂载读写权限。")
			}
		}
		if err := s.mediaCoverWrite(ctx, context, outputBytes); err != nil {
			return nil, err
		}
		value := map[string]any{
			"version": 1, "film_id": context.FilmID, "identity": s.taskIdentity(context.Task),
			"backup": filepath.Base(backup), "poster": "media-cover.jpg", "original_poster": "media-cover.jpg",
			"created_output": false, "edited_at": nowISO(), "source": sourceValue,
			"source_width": img.Bounds().Dx(), "source_height": img.Bounds().Dy(),
			"width": transformed.Bounds().Dx(), "height": transformed.Bounds().Dy(),
			"original_width": img.Bounds().Dx(), "original_height": img.Bounds().Dy(),
		}
		s.coverMu.Lock()
		defer s.coverMu.Unlock()
		if err := s.writeMarkerAt(folder, coverManualMarker, value, ".javsp-manual-cover-", "人工调整标记写入失败："); err != nil {
			return nil, err
		}
		taskID := trimmedOr(stringOf(context.Task["id"]), context.FilmID)
		s.LogOperation("image_processing", map[string]any{"task_id": taskID, "kind": "cover_edit", "status": "completed"})
		s.ReleaseTaskFiles(taskID, "cover_edit", []string{backup}, []string{folder})
		info := s.coverEditInfo(ctx, context, nil, "")
		info.Set("ok", true).Set("source", source)
		return info, nil
	}
	poster := context.Poster
	folder := filepath.Dir(poster)
	s.coverMu.Lock()
	defer s.coverMu.Unlock()
	marker := readMarkerAt(folder, coverManualMarker)
	hadMarker := len(marker) > 0
	output, originalName, created := s.localOutputs(marker, poster)
	previousOutput, previousExisted := fileSnapshot(output)
	missingPoster := !fileExists(poster)
	var backup string
	if missingPoster && !hadMarker {
		backup, marker = "", map[string]any{}
	} else {
		backup, marker, err = s.backupForSave(folder, poster, marker, false)
		if err != nil {
			return nil, err
		}
	}
	createdBackup := backup != "" && (!hadMarker || pythonTruthy(marker["backup_rebuilt"]))
	// Failure cleanup: if a later write/marker/record step fails after the
	// backup image was written, release the small backup/output image pages
	// instead of leaving them cached (success path releases below).
	editTaskID := trimmedOr(stringOf(context.Task["id"]), context.FilmID)
	editApplied := false
	defer func() {
		if !editApplied && backup != "" {
			s.ReleaseTaskFiles(editTaskID, "cover_edit_failed", []string{backup, output}, []string{folder})
		}
	}()
	if err := atomicWriteBytes(output, outputBytes, ".javsp-cover-", filepath.Ext(output)); err != nil {
		return nil, fail(400, "封面写入失败："+err.Error()+"。请检查媒体目录挂载读写权限。")
	}
	value := map[string]any{
		"version": 1, "film_id": context.FilmID, "identity": s.taskIdentity(context.Task),
		"backup": "", "poster": filepath.Base(output), "original_poster": originalName,
		"created_output": bool(created || missingPoster), "edited_at": nowISO(), "source": sourceValue,
		"source_width": img.Bounds().Dx(), "source_height": img.Bounds().Dy(),
		"width": transformed.Bounds().Dx(), "height": transformed.Bounds().Dy(),
		"original_width": img.Bounds().Dx(), "original_height": img.Bounds().Dy(),
	}
	if backup != "" {
		value["backup"] = filepath.Base(backup)
	}
	if err := s.writeMarkerAt(folder, coverManualMarker, value, ".javsp-manual-cover-", "人工调整标记写入失败："); err != nil {
		restoreOutput(output, previousOutput, previousExisted)
		if createdBackup {
			_ = os.Remove(backup)
		}
		return nil, err
	}
	updatedAt, err := s.applyCoverRecords(ctx, context.FilmID, output, value)
	if err != nil {
		return nil, err
	}
	context.Poster = output
	context.Task = deepCopyMap(context.Task)
	context.Task["updated_at"] = updatedAt
	context.Task["artwork_version"] = updatedAt
	s.invalidateDerivatives(output)
	taskID := trimmedOr(stringOf(context.Task["id"]), context.FilmID)
	s.LogOperation("image_processing", map[string]any{"task_id": taskID, "kind": "cover_edit", "status": "completed"})
	s.ReleaseTaskFiles(taskID, "cover_edit", []string{output, poster, backup}, []string{folder})
	editApplied = true
	info := s.coverEditInfo(ctx, context, nil, "")
	info.Set("ok", true).Set("source", source)
	return info, nil
}

// coverEditRestore mirrors cover_edit.restore.
func (s *Service) coverEditRestore(ctx context.Context, context *editContext) (*httpsrv.OrderedMap, error) {
	if err := s.ensureCoverEditable(ctx, context, "poster"); err != nil {
		return nil, err
	}
	if context.Kind == "media" {
		folder := s.mediaFolder(context.FilmID)
		marker := readMarkerAt(folder, coverManualMarker)
		backup := s.backupPath(folder, marker)
		if len(marker) == 0 || backup == "" {
			return nil, fail(409, "没有找到原图备份，无法恢复原图。")
		}
		content, err := s.imageBytes(backup)
		if err != nil {
			return nil, err
		}
		if err := s.mediaCoverWrite(ctx, context, content); err != nil {
			return nil, err
		}
		s.coverMu.Lock()
		_ = os.Remove(filepath.Join(folder, coverManualMarker))
		_ = os.Remove(backup)
		s.coverMu.Unlock()
		info := s.coverEditInfo(ctx, context, nil, "")
		info.Set("ok", true).Set("restored", true)
		return info, nil
	}
	poster := context.Poster
	folder := filepath.Dir(poster)
	s.coverMu.Lock()
	defer s.coverMu.Unlock()
	marker := readMarkerAt(folder, coverManualMarker)
	backup := s.backupPath(folder, marker)
	if len(marker) == 0 || backup == "" {
		return nil, fail(409, "没有找到原图备份，无法恢复原图。可重新刮削生成默认封面。")
	}
	originalName := trimmedOr(marker["original_poster"], trimmedOr(marker["poster"], filepath.Base(poster)))
	original, err := safeChild(folder, originalName)
	if err != nil {
		return nil, err
	}
	outputName := trimmedOr(marker["poster"], filepath.Base(poster))
	output, err := safeChild(folder, outputName)
	if err != nil {
		return nil, err
	}
	if output != poster {
		output = poster
	}
	content, err := s.imageBytes(backup)
	if err != nil {
		return nil, err
	}
	if err := atomicWriteBytes(original, content, ".javsp-cover-", filepath.Ext(original)); err != nil {
		return nil, fail(400, "封面写入失败："+err.Error()+"。请检查媒体目录挂载读写权限。")
	}
	if pythonTruthy(marker["created_output"]) && output != original {
		_ = os.Remove(output)
	}
	_ = os.Remove(filepath.Join(folder, coverManualMarker))
	_ = os.Remove(backup)
	updatedAt, err := s.applyCoverRecords(ctx, context.FilmID, original, map[string]any{})
	if err != nil {
		return nil, err
	}
	context.Poster = original
	context.Task = deepCopyMap(context.Task)
	context.Task["updated_at"] = updatedAt
	context.Task["artwork_version"] = updatedAt
	s.invalidateDerivatives(original)
	info := s.coverEditInfo(ctx, context, nil, "")
	info.Set("ok", true).Set("restored", true)
	return info, nil
}

// coverEditOriginal mirrors cover_edit.original.
func (s *Service) coverEditOriginal(ctx context.Context, context *editContext, source string) ([]byte, string, error) {
	if source == "fanart" {
		content, err := s.fanartBytes(ctx, context)
		if err != nil {
			return nil, "", err
		}
		mediaType, derr := detectMediaType(content)
		if derr != nil {
			mediaType = "application/octet-stream"
		}
		return content, mediaType, nil
	}
	if context.Kind == "media" {
		folder := s.mediaFolder(context.FilmID)
		marker := readMarkerAt(folder, coverManualMarker)
		backup := s.backupPath(folder, marker)
		var content []byte
		var err error
		if backup != "" {
			content, err = s.imageBytes(backup)
		} else {
			content, err = s.mediaCoverBytes(ctx, context)
		}
		if err != nil {
			return nil, "", err
		}
		mediaType, derr := detectMediaType(content)
		if derr != nil {
			return nil, "", fail(400, "原图不是可识别的图片。")
		}
		return content, mediaType, nil
	}
	poster := context.Poster
	if poster == "" {
		return nil, "", fail(404, "当前没有封面。")
	}
	folder := filepath.Dir(poster)
	marker := readMarkerAt(folder, coverManualMarker)
	backup := s.backupPath(folder, marker)
	var content []byte
	var err error
	if backup != "" {
		content, err = s.imageBytes(backup)
	} else if len(marker) > 0 {
		return nil, "", fail(409, "原图备份丢失，无法读取原图。")
	} else {
		content, err = s.imageBytes(poster)
	}
	if err != nil {
		return nil, "", err
	}
	mediaType, derr := detectMediaType(content)
	if derr != nil {
		return nil, "", fail(400, "原图不是可识别的图片。")
	}
	return content, mediaType, nil
}

// coverEditFanartInfo mirrors cover_edit._fanart_info, used by
// GET /api/tasks/{id}/cover/edit?source=fanart.
func (s *Service) coverEditFanartInfo(ctx context.Context, context *editContext, editable *bool, reason string) *httpsrv.OrderedMap {
	task := context.Task
	var folder string
	if context.Kind == "local" {
		if context.Poster != "" {
			folder = filepath.Dir(context.Poster)
		} else {
			folder = s.mediaFolder(context.FilmID)
		}
	} else {
		folder = s.mediaFolder(context.FilmID)
	}
	marker := readMarkerAt(folder, coverManualMarker)
	sourceLabel := "本地文件"
	if context.Kind == "media" {
		sourceLabel = "媒体服务器"
	}
	content, err := s.fanartBytes(ctx, context)
	var sourceWidth, sourceHeight int
	if err == nil {
		var img *image.NRGBA
		img, err = s.openImageBytes(content)
		if err == nil {
			b := img.Bounds()
			sourceWidth, sourceHeight = b.Dx(), b.Dy()
		}
	}
	backup := s.backupPath(folder, marker)
	if err != nil {
		blocked := reason
		if blocked == "" {
			blocked = err.Error()
		}
		return httpsrv.NewOrderedMap().
			Set("editable", false).
			Set("reason", blocked).
			Set("film_id", context.FilmID).
			Set("source", context.Kind).
			Set("source_label", sourceLabel).
			Set("manual", len(marker) > 0).
			Set("backup", backup != "").
			Set("width", 0).
			Set("height", 0).
			Set("original_width", 0).
			Set("original_height", 0).
			Set("urls", s.editURLs(context.FilmID, "", "fanart")).
			Set("edit_source", "fanart").
			Set("fanart_available", false).
			Set("manual_cover", markerPublic(marker))
	}
	width, height := posterCanvasSize(sourceWidth, sourceHeight)
	blocked := reason
	if blocked == "" {
		blocked = blockedEditReason(context)
	}
	if blocked == "" {
		if writable, writableReason := folderWritable(folder); !writable {
			blocked = writableReason
		}
	}
	updatedAt := s.canonicalArtworkVersion(ctx, context.FilmID, task)
	urls := s.editURLs(context.FilmID, updatedAt, "fanart")
	if sourceWidth != width || sourceHeight != height {
		urls.Set("edit", s.preparedURL(context.FilmID, updatedAt, "fanart"))
	}
	ratio := float64(sourceWidth) / float64(maxIntVal(1, sourceHeight))
	warning := ""
	if sourceWidth <= sourceHeight {
		warning = fmt.Sprintf("源图比例 %.2f 不是横版；仍可自由裁剪，保存实际裁剪尺寸。", ratio)
	} else if sourceWidth < 640 || sourceHeight < 360 {
		warning = fmt.Sprintf("源图尺寸不足（%d×%d）；保存实际裁剪尺寸，不放大、不拉伸。", sourceWidth, sourceHeight)
	}
	isEditable := blocked == ""
	if editable != nil {
		isEditable = *editable
	}
	policy := posterPolicy()
	return httpsrv.NewOrderedMap().
		Set("editable", isEditable).
		Set("reason", blocked).
		Set("film_id", context.FilmID).
		Set("source", context.Kind).
		Set("source_label", sourceLabel).
		Set("edit_source", "fanart").
		Set("fanart_available", true).
		Set("manual", len(marker) > 0).
		Set("backup", backup != "").
		Set("backup_missing", len(marker) > 0 && backup == "").
		Set("width", width).
		Set("height", height).
		Set("original_width", sourceWidth).
		Set("original_height", sourceHeight).
		Set("bytes", len(content)).
		Set("urls", urls).
		Set("updated_at", updatedAt).
		Set("manual_cover", markerPublic(marker)).
		Set("target_mode", policy["kind"]).
		Set("target_value", policy["value"]).
		Set("ratio", round4(ratio)).
		Set("nonstandard", bool(warning != "")).
		Set("warning", warning)
}

// mapToTask converts a plain map into the A2 tasks.Task alias.
func mapToTask(item map[string]any) tasks.Task { return tasks.Task(item) }
