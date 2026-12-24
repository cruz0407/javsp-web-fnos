package artwork

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/imaging"
)

const (
	fanartManualMarker  = ".javsp-manual-fanart.json"
	fanartBackupStem    = "fanart.original"
	fanartDefaultRatio  = 1.5
	fanartMinRatio      = 1.2
	fanartMaxRatio      = 2.2
	fanartMaxCandidate  = 16 * 1024 * 1024
	fanartMaxCandidates = 8
)

var fanartRatios = []float64{1.5, 16.0 / 9.0}

var packageSuffixRe = regexp.MustCompile(`(?i)pl\.(?:jpe?g|png|webp)$`)
var fanartTokenRe = regexp.MustCompile(`^[0-9a-f]{12}$`)

func round4(value float64) float64 { return math.RoundToEven(value*10000) / 10000 }

func (s *Service) fanartCacheFolder(filmID string) (string, error) {
	sum := sha256.Sum256([]byte(filmID))
	key := hex.EncodeToString(sum[:])[:32]
	folder := s.dataPath("fanart-edit", key)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return "", fail(400, "无法创建横版主图编辑目录："+err.Error())
	}
	return folder, nil
}

func (s *Service) fanartSelectedImage(filmID string) string {
	folder, err := s.fanartCacheFolder(filmID)
	if err != nil {
		return ""
	}
	return filepath.Join(folder, "selected.img")
}

func (s *Service) fanartSelectedMeta(filmID string) map[string]any {
	folder, err := s.fanartCacheFolder(filmID)
	if err != nil {
		return nil
	}
	return readJSONMapStrict(filepath.Join(folder, "selected.json"))
}

func (s *Service) clearFanartSelected(filmID string) {
	folder, err := s.fanartCacheFolder(filmID)
	if err != nil {
		return
	}
	_ = os.Remove(filepath.Join(folder, "selected.img"))
	_ = os.Remove(filepath.Join(folder, "selected.json"))
}

func (s *Service) fanartCandidatePath(filmID, token string) (string, error) {
	if !fanartTokenRe.MatchString(token) {
		return "", fail(400, "候选横版图编号无效")
	}
	folder, err := s.fanartCacheFolder(filmID)
	if err != nil {
		return "", err
	}
	return filepath.Join(folder, "candidate-"+token+".img"), nil
}

func (s *Service) fanartLocalPath(ctx context.Context, context *editContext) string {
	task := context.Task
	output := mergedOutput(task)
	if value := trimmed(output["fanart_file"]); value != "" {
		return value
	}
	path, _ := s.getBackdropPath(ctx, context.FilmID)
	return path
}

func (s *Service) fanartEditContext(ctx context.Context, taskID string) (*editContext, error) {
	base, err := s.coverEditContext(ctx, taskID)
	if err != nil {
		return nil, err
	}
	out := *base
	if out.Kind == "local" {
		out.Fanart = s.fanartLocalPath(ctx, &out)
	}
	return &out, nil
}

func (s *Service) currentFanartBytes(ctx context.Context, context *editContext) ([]byte, error) {
	if selected := s.fanartSelectedImage(context.FilmID); selected != "" && fileExists(selected) {
		return os.ReadFile(selected)
	}
	if context.Kind == "media" {
		return s.mediaFanartBytes(ctx, context)
	}
	path := context.Fanart
	if path == "" {
		path = s.fanartLocalPath(ctx, context)
	}
	if path == "" || !fileExists(path) {
		return nil, fail(404, "当前没有可调整的横版主图，请先完成刮削或补图。")
	}
	return s.imageBytes(path)
}

func (s *Service) fanartFolder(context *editContext) string {
	if context.Kind == "media" {
		folder, _ := s.fanartCacheFolder(context.FilmID)
		return folder
	}
	if context.Fanart != "" {
		return filepath.Dir(context.Fanart)
	}
	return s.mediaFolder(context.FilmID)
}

func validateFanartRatio(value any) (float64, error) {
	ratio := fanartDefaultRatio
	if value != nil {
		if _, ok := value.(string); ok {
			trimmedValue := strings.TrimSpace(stringOf(value))
			if trimmedValue == "" {
				ratio = fanartDefaultRatio
			} else {
				f, ok := strictFloat(value)
				if !ok {
					return 0, fail(400, "横版比例参数无效")
				}
				ratio = f
			}
		} else {
			f, ok := strictFloat(value)
			if !ok {
				return 0, fail(400, "横版比例参数无效")
			}
			ratio = f
		}
	}
	if math.IsNaN(ratio) || ratio < fanartMinRatio || ratio > fanartMaxRatio {
		return 0, fail(400, "横版比例需在 1.2 到 2.2 之间")
	}
	for _, known := range fanartRatios {
		if math.Abs(ratio-known) < 0.02 {
			return known, nil
		}
	}
	return 0, fail(400, "横版比例只支持 3:2 或 16:9")
}

func fanartRatioUnits(ratio float64) (int, int, error) {
	if math.IsNaN(ratio) || ratio < fanartMinRatio || ratio > fanartMaxRatio {
		return 0, 0, fail(400, "横版比例需在 1.2 到 2.2 之间")
	}
	for _, known := range fanartRatios {
		if math.Abs(ratio-known) < 0.02 {
			if known == 1.5 {
				return 3, 2, nil
			}
			return 16, 9, nil
		}
	}
	return 0, 0, fail(400, "横版比例只支持 3:2 或 16:9")
}

func defaultFanartCrop(width, height int, ratio float64) map[string]any {
	if width < 1 {
		width = 1
	}
	if height < 1 {
		height = 1
	}
	targetWidth := math.Min(float64(width), float64(height)*ratio)
	targetHeight := targetWidth / ratio
	return map[string]any{
		"x":      (float64(width) - targetWidth) / 2 / float64(width),
		"y":      (float64(height) - targetHeight) / 2 / float64(height),
		"width":  targetWidth / float64(width),
		"height": targetHeight / float64(height),
	}
}

func fanartCropImage(img *image.NRGBA, crop map[string]any, ratio float64) (*image.NRGBA, error) {
	b := img.Bounds()
	width, height := b.Dx(), b.Dy()
	var value map[string]float64
	if crop == nil {
		def := defaultFanartCrop(width, height, ratio)
		value = map[string]float64{
			"x": def["x"].(float64), "y": def["y"].(float64),
			"width": def["width"].(float64), "height": def["height"].(float64),
		}
	} else {
		var err error
		value, err = normalizeCropMap(crop, width, height)
		if err != nil {
			return nil, err
		}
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
	numerator, denominator, err := fanartRatioUnits(ratio)
	if err != nil {
		return nil, err
	}
	unitF := math.Min(float64(reqW)/float64(numerator), float64(reqH)/float64(denominator))
	unit := int(unitF)
	if unit < 1 {
		return nil, fail(400, "横版主图尺寸过小，无法按要求比例裁剪")
	}
	cropW := unit * numerator
	if cropW > width {
		cropW = width
	}
	cropH := unit * denominator
	if cropH > height {
		cropH = height
	}
	left = clampInt(left, 0, width-cropW)
	top = clampInt(top, 0, height-cropH)
	return cropRect(img, left, top, cropW, cropH), nil
}

func transformFanartImage(img *image.NRGBA, rotation int, crop map[string]any, ratio float64) (*image.NRGBA, error) {
	rotated, err := rotateImage(img, rotation)
	if err != nil {
		return nil, err
	}
	return fanartCropImage(rotated, crop, ratio)
}

type fanartShape struct {
	Ratio        float64
	Preferred    bool
	Accepted     bool
	Insufficient bool
	Nonstandard  bool
	Reason       string
}

func fanartGeometry(width, height int) fanartShape {
	if height < 1 {
		height = 1
	}
	ratio := float64(width) / float64(height)
	area := width * height
	usable := width >= 640 && height >= 360 && width >= 120 && height >= 120 && area >= 160*90
	accepted := usable && width > height
	insufficient := width < 640 || height < 360
	var reasons []string
	if width <= height {
		reasons = append(reasons, fmt.Sprintf("比例 %.2f 不是横版", ratio))
	}
	if !usable {
		reasons = append(reasons, fmt.Sprintf("分辨率 %d×%d 过低或接近缩略图", width, height))
	} else if insufficient {
		reasons = append(reasons, fmt.Sprintf("源图尺寸不足（%d×%d），保留原始像素不放大", width, height))
	}
	return fanartShape{
		Ratio: ratio, Preferred: accepted, Accepted: accepted,
		Insufficient: insufficient, Nonstandard: !accepted, Reason: strings.Join(reasons, "；"),
	}
}

func fanartWarning(width, height int, ratio float64) string {
	shape := fanartGeometry(width, height)
	var problems []string
	if shape.Insufficient {
		problems = append(problems, fmt.Sprintf("源图尺寸不足（%d×%d）", width, height))
	}
	if shape.Ratio <= 1 {
		problems = append(problems, fmt.Sprintf("比例 %.2f 不是横版", ratio))
	}
	if len(problems) == 0 {
		return ""
	}
	return strings.Join(problems, "；") + "；已保留实际尺寸与比例，不会放大、拉伸或静默裁剪。"
}

func sourceKindURL(rawURL string) string {
	parts, err := urlParts(rawURL)
	if err != nil {
		return "other"
	}
	host := strings.ToLower(parts.host)
	path := strings.ToLower(parts.path)
	if host == "pics.dmm.co.jp" || host == "pics.dmm.com" || strings.HasSuffix(host, ".dmm.co.jp") || strings.HasSuffix(host, ".dmm.com") {
		if packageSuffixRe.MatchString(path) {
			return "dmm_package"
		}
		return "dmm"
	}
	if strings.Contains(host, "jdbstatic") || strings.Contains(host, "javdb") {
		return "javdb"
	}
	for _, name := range []string{"javbus", "jav321", "avsox", "javlib", "airav"} {
		if strings.Contains(host, name) {
			return "metadata_site"
		}
	}
	return "other"
}

func fanartProbe(url, path string, order int) (*httpsrv.OrderedMap, error) {
	img, err := imaging.DecodeFile(path)
	if err != nil {
		return nil, err
	}
	data, _ := os.ReadFile(path)
	oriented := imaging.AutoOrient(img, data)
	b := oriented.Bounds()
	width, height := b.Dx(), b.Dy()
	if width < 1 {
		width = 1
	}
	if height < 1 {
		height = 1
	}
	shape := fanartGeometry(width, height)
	return httpsrv.NewOrderedMap().
		Set("url", url).
		Set("width", width).
		Set("height", height).
		Set("ratio", round4(shape.Ratio)).
		Set("kind", sourceKindURL(url)).
		Set("preferred", shape.Preferred).
		Set("standard", shape.Accepted).
		Set("accepted", shape.Accepted).
		Set("insufficient", shape.Insufficient).
		Set("nonstandard", shape.Nonstandard).
		Set("reason", shape.Reason).
		Set("score", width*height).
		Set("order", order), nil
}

func fanartMarkerPublic(marker map[string]any) *httpsrv.OrderedMap {
	if len(marker) == 0 {
		return nil
	}
	return httpsrv.NewOrderedMap().
		Set("enabled", true).
		Set("edited_at", stringOf(marker["edited_at"])).
		Set("backup", stringOf(marker["backup"])).
		Set("fanart", stringOf(marker["fanart"])).
		Set("original_fanart", stringOf(marker["original_fanart"])).
		Set("width", intOf(marker["width"], 0)).
		Set("height", intOf(marker["height"], 0)).
		Set("ratio", floatOf(marker["ratio"], 0)).
		Set("original_width", intOf(marker["original_width"], 0)).
		Set("original_height", intOf(marker["original_height"], 0)).
		Set("source", trimmedOr(marker["source"], "web"))
}

func (s *Service) fanartBackupPath(folder string, marker map[string]any) string {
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

func (s *Service) fanartSelectedPublic(context *editContext) *httpsrv.OrderedMap {
	meta := s.fanartSelectedMeta(context.FilmID)
	if len(meta) == 0 {
		return nil
	}
	selected := s.fanartSelectedImage(context.FilmID)
	if selected == "" || !fileExists(selected) {
		return nil
	}
	return httpsrv.NewOrderedMap().
		Set("url", stringOf(meta["url"])).
		Set("token", stringOf(meta["token"])).
		Set("width", intOf(meta["width"], 0)).
		Set("height", intOf(meta["height"], 0)).
		Set("ratio", round4(floatOf(meta["ratio"], 0)))
}

func (s *Service) fanartURLs(context *editContext, updatedAt string) *httpsrv.OrderedMap {
	encoded := quotePath(context.FilmID)
	version := quotePath(updatedAt)
	suffix := ""
	if version != "" {
		suffix = "?v=" + version
	}
	selected := s.fanartSelectedMeta(context.FilmID)
	token := stringOf(selected["token"])
	base := "/api/tasks/" + encoded + "/cover/edit/fanart"
	cover := "/api/tasks/" + encoded + "/backdrop" + suffix
	if token != "" {
		cover = base + "/selected?v=" + token
	}
	thumbnail := cover
	if strings.Contains(thumbnail, "?") {
		thumbnail += "&width=480"
	} else {
		thumbnail += "?width=480"
	}
	original := base + "/original" + suffix
	return httpsrv.NewOrderedMap().Set("cover", cover).Set("thumbnail", thumbnail).Set("original", original)
}

func fanartBlocked(context *editContext) string {
	if reason := blockedEditReason(context); reason != "" {
		return reason
	}
	if context.Kind == "local" && context.Fanart == "" {
		return "当前没有可调整的横版主图，请先完成刮削或补图。"
	}
	return ""
}

func (s *Service) fanartEditInfo(ctx context.Context, context *editContext, editable *bool, reason string) *httpsrv.OrderedMap {
	task := context.Task
	folder := s.fanartFolder(context)
	marker := readMarkerAt(folder, fanartManualMarker)
	selected := s.fanartSelectedPublic(context)
	content, err := s.currentFanartBytes(ctx, context)
	if err != nil {
		blocked := reason
		if blocked == "" {
			blocked = err.Error()
		}
		if blocked == "" {
			blocked = fanartBlocked(context)
		}
		backup := s.fanartBackupPath(folder, marker)
		return httpsrv.NewOrderedMap().
			Set("editable", false).
			Set("reason", blocked).
			Set("film_id", context.FilmID).
			Set("source", context.Kind).
			Set("source_label", fanartSourceLabel(context)).
			Set("manual", len(marker) > 0).
			Set("backup", backup != "").
			Set("width", 0).
			Set("height", 0).
			Set("original_width", 0).
			Set("original_height", 0).
			Set("ratio", 0).
			Set("suggested_ratio", fanartDefaultRatio).
			Set("urls", s.fanartURLs(context, "")).
			Set("manual_fanart", fanartMarkerPublic(marker)).
			Set("selected", selected).
			Set("path", context.Fanart).
			Set("warning", "")
	}
	img, err := s.openImageBytes(content)
	if err != nil {
		backup := s.fanartBackupPath(folder, marker)
		blocked := reason
		if blocked == "" {
			blocked = err.Error()
		}
		return httpsrv.NewOrderedMap().
			Set("editable", false).
			Set("reason", blocked).
			Set("film_id", context.FilmID).
			Set("source", context.Kind).
			Set("source_label", fanartSourceLabel(context)).
			Set("manual", len(marker) > 0).
			Set("backup", backup != "").
			Set("width", 0).
			Set("height", 0).
			Set("original_width", 0).
			Set("original_height", 0).
			Set("ratio", 0).
			Set("suggested_ratio", fanartDefaultRatio).
			Set("urls", s.fanartURLs(context, "")).
			Set("manual_fanart", fanartMarkerPublic(marker)).
			Set("selected", selected).
			Set("path", context.Fanart).
			Set("warning", "")
	}
	b := img.Bounds()
	width, height := b.Dx(), b.Dy()
	ratio := float64(width) / float64(maxIntVal(1, height))
	backup := s.fanartBackupPath(folder, marker)
	originalSize := [2]int{width, height}
	if backup != "" {
		if ow, oh, err := s.imageSize(backup); err == nil {
			originalSize = [2]int{ow, oh}
		}
	}
	blocked := reason
	if blocked == "" {
		blocked = fanartBlocked(context)
	}
	if blocked == "" {
		if writable, writableReason := folderWritable(folder); !writable {
			blocked = writableReason
		}
	}
	updatedAt := s.canonicalArtworkVersion(ctx, context.FilmID, task)
	suggested := fanartDefaultRatio
	if ratio >= fanartMinRatio && ratio <= fanartMaxRatio {
		bestDiff := math.Inf(1)
		for _, known := range fanartRatios {
			diff := math.Abs(known - ratio)
			if diff < bestDiff {
				bestDiff = diff
				suggested = known
			}
		}
	}
	isEditable := blocked == ""
	if editable != nil {
		isEditable = *editable
	}
	result := httpsrv.NewOrderedMap().
		Set("editable", isEditable).
		Set("reason", blocked).
		Set("film_id", context.FilmID).
		Set("source", context.Kind).
		Set("source_label", fanartSourceLabel(context)).
		Set("manual", len(marker) > 0).
		Set("backup", backup != "").
		Set("width", width).
		Set("height", height).
		Set("ratio", round4(ratio)).
		Set("suggested_ratio", suggested).
		Set("original_width", originalSize[0]).
		Set("original_height", originalSize[1]).
		Set("bytes", len(content)).
		Set("urls", s.fanartURLs(context, updatedAt)).
		Set("updated_at", updatedAt).
		Set("warning", fanartWarning(width, height, ratio)).
		Set("nonstandard", fanartGeometry(width, height).Nonstandard).
		Set("manual_fanart", fanartMarkerPublic(marker)).
		Set("selected", selected)
	if context.Kind == "local" && context.Fanart != "" {
		result.Set("path", context.Fanart)
	}
	return result
}

func fanartSourceLabel(context *editContext) string {
	if context.Kind == "media" {
		return "媒体服务器"
	}
	return "本地文件"
}

func maxIntVal(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func (s *Service) ensureFanartEditable(ctx context.Context, context *editContext) error {
	if blocked := fanartBlocked(context); blocked != "" {
		return fail(400, blocked)
	}
	folder := s.fanartFolder(context)
	if writable, reason := folderWritable(folder); !writable {
		return fail(403, reason)
	}
	return nil
}

func (s *Service) fanartPreview(ctx context.Context, context *editContext, rotation int, crop map[string]any, ratioValue any) (*httpsrv.OrderedMap, error) {
	if err := s.ensureFanartEditable(ctx, context); err != nil {
		return nil, err
	}
	ratio, err := validateFanartRatio(ratioValue)
	if err != nil {
		return nil, err
	}
	content, err := s.currentFanartBytes(ctx, context)
	if err != nil {
		return nil, err
	}
	img, err := s.openImageBytes(content)
	if err != nil {
		return nil, err
	}
	transformed, err := transformFanartImage(img, rotation, crop, ratio)
	if err != nil {
		return nil, err
	}
	payload, err := previewPayload(transformed)
	if err != nil {
		return nil, fail(400, "横版主图调整失败："+err.Error())
	}
	var cropOut any
	if crop != nil {
		cropOut = crop
	}
	w := transformed.Bounds().Dx()
	h := maxIntVal(1, transformed.Bounds().Dy())
	payload.Set("rotation", rotationMod360(rotation)).
		Set("crop", cropOut).
		Set("ratio", ratio).
		Set("warning", fanartWarning(w, h, float64(w)/float64(h)))
	return payload, nil
}

func fanartImageSources(task map[string]any) map[string]any {
	sources := mapValue(task, "image_sources")
	if len(sources) == 0 {
		if progress := mapValue(task, "progress"); progress != nil {
			if fallback := mapValue(progress, "image_sources"); len(fallback) > 0 {
				sources = fallback
			}
		}
	}
	return sources
}

func fanartCandidateURLs(task map[string]any) []string {
	sources := fanartImageSources(task)
	if sources == nil {
		return nil
	}
	var urls []string
	add := func(value any) {
		text, ok := value.(string)
		if !ok {
			return
		}
		if !strings.HasPrefix(text, "http://") && !strings.HasPrefix(text, "https://") {
			return
		}
		if !containsString(urls, text) {
			urls = append(urls, text)
		}
	}
	for _, value := range asList(sources["cover_urls"]) {
		add(value)
	}
	if source := mapValue(sources, "fanart_source"); source != nil {
		add(source["url"])
	}
	return urls
}

func (s *Service) fanartCandidates(ctx context.Context, context *editContext) (*httpsrv.OrderedMap, error) {
	urls := fanartCandidateURLs(context.Task)
	if len(urls) > fanartMaxCandidates {
		urls = urls[:fanartMaxCandidates]
	}
	items := []any{}
	for _, rawURL := range urls {
		content, _, err := s.fetchPublicImage(ctx, rawURL, "")
		if err != nil {
			items = append(items, httpsrv.NewOrderedMap().
				Set("url", rawURL).
				Set("token", "").
				Set("width", 0).
				Set("height", 0).
				Set("ratio", 0).
				Set("kind", sourceKindURL(rawURL)).
				Set("standard", false).
				Set("insufficient", true).
				Set("reason", err.Error()).
				Set("score", -1000))
			continue
		}
		if len(content) == 0 || len(content) > fanartMaxCandidate {
			// Python continues without adding an item for empty/oversized bodies.
			continue
		}
		if _, derr := imaging.DecodeBytes(content); derr != nil {
			items = append(items, httpsrv.NewOrderedMap().
				Set("url", rawURL).
				Set("token", "").
				Set("width", 0).
				Set("height", 0).
				Set("ratio", 0).
				Set("kind", sourceKindURL(rawURL)).
				Set("standard", false).
				Set("insufficient", true).
				Set("reason", derr.Error()).
				Set("score", -1000))
			continue
		}
		sum := sha256.Sum256([]byte(rawURL))
		token := hex.EncodeToString(sum[:])[:12]
		target, err := s.fanartCandidatePath(context.FilmID, token)
		if err != nil {
			items = append(items, httpsrv.NewOrderedMap().
				Set("url", rawURL).
				Set("token", "").
				Set("width", 0).
				Set("height", 0).
				Set("ratio", 0).
				Set("kind", sourceKindURL(rawURL)).
				Set("standard", false).
				Set("insufficient", true).
				Set("reason", err.Error()).
				Set("score", -1000))
			continue
		}
		if err := atomicWriteBytes(target, content, ".javsp-cover-", filepath.Ext(target)); err != nil {
			err = fail(400, "封面写入失败："+err.Error()+"。请检查媒体目录挂载读写权限。")
			items = append(items, httpsrv.NewOrderedMap().
				Set("url", rawURL).
				Set("token", "").
				Set("width", 0).
				Set("height", 0).
				Set("ratio", 0).
				Set("kind", sourceKindURL(rawURL)).
				Set("standard", false).
				Set("insufficient", true).
				Set("reason", err.Error()).
				Set("score", -1000))
			continue
		}
		value, perr := fanartProbe(rawURL, target, 0)
		if perr != nil {
			items = append(items, httpsrv.NewOrderedMap().
				Set("url", rawURL).
				Set("token", "").
				Set("width", 0).
				Set("height", 0).
				Set("ratio", 0).
				Set("kind", sourceKindURL(rawURL)).
				Set("standard", false).
				Set("insufficient", true).
				Set("reason", perr.Error()).
				Set("score", -1000))
			continue
		}
		value.Set("token", token)
		items = append(items, value)
	}
	sort.SliceStable(items, func(i, j int) bool {
		mi := asOrdered(items[i])
		mj := asOrdered(items[j])
		return intOf(mi["score"], 0) > intOf(mj["score"], 0)
	})
	recommended := ""
	for _, item := range items {
		m := asOrdered(item)
		if pythonTruthy(m["standard"]) {
			recommended = stringOf(m["token"])
			break
		}
	}
	if recommended == "" && len(items) > 0 {
		recommended = stringOf(asOrdered(items[0])["token"])
	}
	for _, item := range items {
		if ordered, ok := item.(*httpsrv.OrderedMap); ok {
			tokenValue, _ := ordered.Get("token")
			ordered.Set("recommended", recommended != "" && stringOf(tokenValue) == recommended)
			continue
		}
		if m := asMap(item); m != nil {
			m["recommended"] = recommended != "" && stringOf(m["token"]) == recommended
		}
	}
	return httpsrv.NewOrderedMap().Set("items", items).Set("selected", s.fanartSelectedPublic(context)), nil
}

func asOrdered(value any) map[string]any {
	if m, ok := value.(*httpsrv.OrderedMap); ok {
		return asMap(m)
	}
	return asMap(value)
}

func (s *Service) fanartCandidateURL(context *editContext, token string) string {
	for _, rawURL := range fanartCandidateURLs(context.Task) {
		sum := sha256.Sum256([]byte(rawURL))
		if hex.EncodeToString(sum[:])[:12] == token {
			return rawURL
		}
	}
	return ""
}

func (s *Service) fanartSelect(ctx context.Context, context *editContext, token string) (*httpsrv.OrderedMap, error) {
	if err := s.ensureFanartEditable(ctx, context); err != nil {
		return nil, err
	}
	source, err := s.fanartCandidatePath(context.FilmID, token)
	if err != nil {
		return nil, err
	}
	if !fileExists(source) {
		return nil, fail(404, "候选横版图已失效，请重新获取候选源。")
	}
	content, err := os.ReadFile(source)
	if err != nil {
		return nil, fail(404, "候选横版图已失效，请重新获取候选源。")
	}
	cfg, _, err := imaging.DecodeConfigBytes(content)
	if err != nil {
		return nil, fail(400, "横版主图不是可识别的图片。")
	}
	width, height := cfg.Width, cfg.Height
	folder, err := s.fanartCacheFolder(context.FilmID)
	if err != nil {
		return nil, err
	}
	if err := atomicWriteBytes(filepath.Join(folder, "selected.img"), content, ".javsp-cover-", ".img"); err != nil {
		return nil, fail(400, "封面写入失败："+err.Error()+"。请检查媒体目录挂载读写权限。")
	}
	payload := canonicalJSON(map[string]any{
		"token": token, "width": width, "height": height,
		"ratio": float64(width) / float64(maxIntVal(1, height)),
		"url":   s.fanartCandidateURL(context, token),
	})
	if err := atomicWriteBytes(filepath.Join(folder, "selected.json"), []byte(payload), ".javsp-cover-", ".json"); err != nil {
		return nil, fail(400, "封面写入失败："+err.Error()+"。请检查媒体目录挂载读写权限。")
	}
	return s.fanartEditInfo(ctx, context, nil, ""), nil
}

func (s *Service) fanartDeselect(ctx context.Context, context *editContext) *httpsrv.OrderedMap {
	s.clearFanartSelected(context.FilmID)
	return s.fanartEditInfo(ctx, context, nil, "")
}

func (s *Service) fanartSelectedBytes(ctx context.Context, context *editContext) ([]byte, string, error) {
	path := s.fanartSelectedImage(context.FilmID)
	if path == "" || !fileExists(path) {
		return nil, "", fail(404, "没有选择候选横版图")
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, "", fail(404, "没有选择候选横版图")
	}
	return content, "image/jpeg", nil
}

func mediaTypeOr400(content []byte) (string, error) {
	mediaType, err := detectMediaType(content)
	if err != nil {
		return "", fail(400, "横版主图不是可识别的图片。")
	}
	return mediaType, nil
}

func (s *Service) fanartOriginal(ctx context.Context, context *editContext) ([]byte, string, error) {
	folder := s.fanartFolder(context)
	marker := readMarkerAt(folder, fanartManualMarker)
	backup := s.fanartBackupPath(folder, marker)
	var content []byte
	var err error
	if backup != "" {
		content, err = s.imageBytes(backup)
	} else if context.Kind == "media" {
		content, err = s.mediaFanartBytes(ctx, context)
	} else {
		path := context.Fanart
		if path == "" || !fileExists(path) {
			return nil, "", fail(404, "当前没有横版主图。")
		}
		content, err = s.imageBytes(path)
	}
	if err != nil {
		return nil, "", err
	}
	mediaType, err := mediaTypeOr400(content)
	if err != nil {
		return nil, "", err
	}
	return content, mediaType, nil
}

func (s *Service) fanartLocalOutputs(marker map[string]any, fanart string) (string, string, bool) {
	folder := filepath.Dir(fanart)
	if len(marker) > 0 {
		name := stringOf(marker["fanart"])
		if name == "" {
			name = filepath.Base(fanart)
		}
		output, err := safeChild(folder, name)
		if err != nil {
			output = fanart
		}
		originalName := stringOf(marker["original_fanart"])
		if originalName == "" {
			originalName = filepath.Base(output)
		}
		return output, originalName, pythonTruthy(marker["created_output"])
	}
	ext := strings.ToLower(filepath.Ext(fanart))
	if ext == ".jpg" || ext == ".jpeg" {
		return fanart, filepath.Base(fanart), false
	}
	return strings.TrimSuffix(fanart, filepath.Ext(fanart)) + ".jpg", filepath.Base(fanart), true
}

func (s *Service) fanartSourceValue(context *editContext) map[string]any {
	sources := fanartImageSources(context.Task)
	if sources == nil {
		return map[string]any{}
	}
	source := mapValue(sources, "fanart_source")
	if source == nil {
		return map[string]any{}
	}
	return deepCopyMap(source)
}

func fanartManualSource(width, height int) map[string]any {
	shape := fanartGeometry(width, height)
	return map[string]any{
		"url": "", "width": width, "height": height,
		"ratio": round4(float64(width) / float64(maxIntVal(1, height))),
		"sha12": "", "kind": "manual", "manual": true,
		"standard": true, "accepted": true,
		"preferred": shape.Preferred, "insufficient": shape.Insufficient,
		"nonstandard": shape.Nonstandard, "reason": shape.Reason,
	}
}

func fanartMarkerValue(context *editContext, backup, output, original string, created bool, img, transformed *image.NRGBA, previous map[string]any) map[string]any {
	return map[string]any{
		"version": 1, "film_id": context.FilmID, "identity": sTaskIdentity(context.Task),
		"backup": backup, "fanart": output, "original_fanart": original,
		"created_output": created, "edited_at": nowISO(), "source": "web",
		"width": transformed.Bounds().Dx(), "height": transformed.Bounds().Dy(),
		"ratio":          round4(float64(transformed.Bounds().Dx()) / float64(maxIntVal(1, transformed.Bounds().Dy()))),
		"original_width": img.Bounds().Dx(), "original_height": img.Bounds().Dy(),
		"previous_source": deepCopyMap(previous),
	}
}

// sTaskIdentity avoids importing tasks in fanartedit; same rule as
// cover_edit._identity.
func sTaskIdentity(task map[string]any) string {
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

func (s *Service) applyFanartRecords(ctx context.Context, filmID, fanart string, marker map[string]any, source map[string]any) (string, error) {
	timestamp := nowISO()
	var manual any
	if len(marker) > 0 {
		manual = fanartMarkerPublic(marker)
	}
	hasSource := len(source) > 0
	mutate := func(item map[string]any) {
		item["updated_at"] = timestamp
		item["artwork_version"] = timestamp
		output := deepCopyMap(mapValue(item, "image_output"))
		if output == nil {
			output = map[string]any{}
		}
		output["fanart_file"] = fanart
		output["save_dir"] = filepath.Dir(fanart)
		item["image_output"] = output
		sources := deepCopyMap(mapValue(item, "image_sources"))
		if sources == nil {
			sources = map[string]any{}
		}
		if hasSource {
			sources["fanart_source"] = deepCopyMap(source)
		} else {
			delete(sources, "fanart_source")
		}
		item["image_sources"] = sources
		if hasSource {
			item["fanart_source"] = deepCopyMap(source)
		} else {
			delete(item, "fanart_source")
		}
		if manual != nil {
			item["manual_fanart"] = manual
		} else {
			delete(item, "manual_fanart")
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
		return "", fail(404, "影片记录不存在，无法保存横版主图。")
	}
	mutate(item)
	if s.deps.Tasks != nil {
		if _, err := s.deps.Tasks.CatalogDiscoveryMany(ctx, []map[string]any{item}); err != nil {
			return "", fail(500, "影片记录保存失败："+err.Error())
		}
	}
	return trimmedOr(item["updated_at"], timestamp), nil
}

// fanartSave mirrors fanart_edit.save.
func (s *Service) fanartSave(ctx context.Context, context *editContext, rotation int, crop map[string]any, ratioValue any) (*httpsrv.OrderedMap, error) {
	if err := s.ensureFanartEditable(ctx, context); err != nil {
		return nil, err
	}
	ratio, err := validateFanartRatio(ratioValue)
	if err != nil {
		return nil, err
	}
	rawBytes, err := s.currentFanartBytes(ctx, context)
	if err != nil {
		return nil, err
	}
	img, err := s.openImageBytes(rawBytes)
	if err != nil {
		return nil, err
	}
	transformed, err := transformFanartImage(img, rotation, crop, ratio)
	if err != nil {
		return nil, err
	}
	outputBytes, err := encodeJPEG(transformed, 92, 0, 0)
	if err != nil {
		return nil, fail(400, "横版主图调整失败："+err.Error())
	}
	previous := s.fanartSourceValue(context)
	source := fanartManualSource(transformed.Bounds().Dx(), transformed.Bounds().Dy())
	if context.Kind == "media" {
		folder := s.fanartFolder(context)
		marker := readMarkerAt(folder, fanartManualMarker)
		var backup string
		if len(marker) > 0 {
			backup = s.fanartBackupPath(folder, marker)
			if backup == "" {
				return nil, fail(409, "原图备份丢失，无法继续编辑。请检查媒体库横版主图备份。")
			}
		} else {
			backup = filepath.Join(folder, fanartBackupStem+".jpg")
			if fileExists(backup) {
				backup = filepath.Join(folder, fanartBackupStem+"-"+randomHex(4)+".jpg")
			}
			original, err := s.mediaFanartBytes(ctx, context)
			if err != nil {
				return nil, err
			}
			if err := atomicWriteBytes(backup, original, ".javsp-cover-", filepath.Ext(backup)); err != nil {
				return nil, fail(400, "封面写入失败："+err.Error()+"。请检查媒体目录挂载读写权限。")
			}
		}
		if err := s.mediaFanartWrite(ctx, context, outputBytes); err != nil {
			return nil, err
		}
		value := fanartMarkerValue(context, filepath.Base(backup), "media-fanart.jpg", "media-fanart.jpg", false, img, transformed, previous)
		s.fanartMu.Lock()
		err = s.writeMarkerAt(folder, fanartManualMarker, value, ".javsp-manual-fanart-", "人工横版主图标记写入失败：")
		s.fanartMu.Unlock()
		if err != nil {
			return nil, err
		}
		currentTask := context.Task
		target := trimmed(mergedOutput(currentTask)["fanart_file"])
		if target == "" {
			target = filepath.Join(folder, "media-fanart.jpg")
		}
		if _, err := s.applyFanartRecords(ctx, context.FilmID, target, value, source); err != nil {
			return nil, err
		}
		s.clearFanartSelected(context.FilmID)
		taskID := trimmedOr(stringOf(context.Task["id"]), context.FilmID)
		s.LogOperation("image_processing", map[string]any{"task_id": taskID, "kind": "fanart_edit", "status": "completed"})
		s.ReleaseTaskFiles(taskID, "fanart_edit", []string{backup}, []string{folder})
		info := s.fanartEditInfo(ctx, context, nil, "")
		info.Set("ok", true)
		return info, nil
	}
	fanart := context.Fanart
	if fanart == "" || !fileExists(fanart) {
		return nil, fail(404, "当前没有可调整的横版主图，请先完成刮削或补图。")
	}
	folder := filepath.Dir(fanart)
	s.fanartMu.Lock()
	defer s.fanartMu.Unlock()
	marker := readMarkerAt(folder, fanartManualMarker)
	output, originalName, created := s.fanartLocalOutputs(marker, fanart)
	previousOutput, previousExisted := fileSnapshot(output)
	createdBackup := len(marker) == 0
	backup, marker, err := s.backupForSave(folder, fanart, marker, true)
	if err != nil {
		return nil, err
	}
	// Failure cleanup: if a later write/marker/record step fails after the
	// backup image was written, release the small backup/output image pages
	// (success path releases below).
	editTaskID := trimmedOr(stringOf(context.Task["id"]), context.FilmID)
	editApplied := false
	defer func() {
		if !editApplied && backup != "" {
			s.ReleaseTaskFiles(editTaskID, "fanart_edit_failed", []string{backup, output}, []string{folder})
		}
	}()
	if err := atomicWriteBytes(output, outputBytes, ".javsp-cover-", filepath.Ext(output)); err != nil {
		return nil, fail(400, "封面写入失败："+err.Error()+"。请检查媒体目录挂载读写权限。")
	}
	value := fanartMarkerValue(context, filepath.Base(backup), filepath.Base(output), originalName, created, img, transformed, previous)
	if err := s.writeMarkerAt(folder, fanartManualMarker, value, ".javsp-manual-fanart-", "人工横版主图标记写入失败："); err != nil {
		restoreOutput(output, previousOutput, previousExisted)
		if createdBackup {
			_ = os.Remove(backup)
		}
		return nil, err
	}
	updatedAt, err := s.applyFanartRecords(ctx, context.FilmID, output, value, source)
	if err != nil {
		return nil, err
	}
	context.Fanart = output
	context.Task = deepCopyMap(context.Task)
	context.Task["updated_at"] = updatedAt
	context.Task["artwork_version"] = updatedAt
	s.invalidateDerivatives(output)
	s.clearFanartSelected(context.FilmID)
	taskID := trimmedOr(stringOf(context.Task["id"]), context.FilmID)
	s.LogOperation("image_processing", map[string]any{"task_id": taskID, "kind": "fanart_edit", "status": "completed"})
	s.ReleaseTaskFiles(taskID, "fanart_edit", []string{output, fanart, backup}, []string{folder})
	editApplied = true
	info := s.fanartEditInfo(ctx, context, nil, "")
	info.Set("ok", true)
	return info, nil
}

// fanartRestore mirrors fanart_edit.restore.
func (s *Service) fanartRestore(ctx context.Context, context *editContext) (*httpsrv.OrderedMap, error) {
	if err := s.ensureFanartEditable(ctx, context); err != nil {
		return nil, err
	}
	folder := s.fanartFolder(context)
	marker := readMarkerAt(folder, fanartManualMarker)
	backup := s.fanartBackupPath(folder, marker)
	if len(marker) == 0 || backup == "" {
		return nil, fail(409, "没有找到原图备份，无法恢复横版主图。")
	}
	previous := mapValue(marker, "previous_source")
	if previous == nil {
		previous = map[string]any{}
	}
	if context.Kind == "media" {
		content, err := s.imageBytes(backup)
		if err != nil {
			return nil, err
		}
		if err := s.mediaFanartWrite(ctx, context, content); err != nil {
			return nil, err
		}
		s.fanartMu.Lock()
		_ = os.Remove(filepath.Join(folder, fanartManualMarker))
		_ = os.Remove(backup)
		s.fanartMu.Unlock()
		target := trimmed(mergedOutput(context.Task)["fanart_file"])
		if target != "" {
			if _, err := s.applyFanartRecords(ctx, context.FilmID, target, map[string]any{}, previous); err != nil {
				return nil, err
			}
		}
		s.clearFanartSelected(context.FilmID)
		info := s.fanartEditInfo(ctx, context, nil, "")
		info.Set("ok", true).Set("restored", true)
		return info, nil
	}
	fanart := context.Fanart
	if fanart == "" {
		return nil, fail(404, "当前没有横版主图。")
	}
	s.fanartMu.Lock()
	defer s.fanartMu.Unlock()
	originalName := trimmedOr(marker["original_fanart"], trimmedOr(marker["fanart"], filepath.Base(fanart)))
	original, err := safeChild(folder, originalName)
	if err != nil {
		return nil, err
	}
	outputName := trimmedOr(marker["fanart"], filepath.Base(fanart))
	output, err := safeChild(folder, outputName)
	if err != nil {
		return nil, err
	}
	if output != fanart {
		output = fanart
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
	_ = os.Remove(filepath.Join(folder, fanartManualMarker))
	_ = os.Remove(backup)
	updatedAt, err := s.applyFanartRecords(ctx, context.FilmID, original, map[string]any{}, previous)
	if err != nil {
		return nil, err
	}
	context.Fanart = original
	context.Task = deepCopyMap(context.Task)
	context.Task["updated_at"] = updatedAt
	context.Task["artwork_version"] = updatedAt
	s.invalidateDerivatives(original)
	s.clearFanartSelected(context.FilmID)
	info := s.fanartEditInfo(ctx, context, nil, "")
	info.Set("ok", true).Set("restored", true)
	return info, nil
}
