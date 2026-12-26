package httpsrv

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// TaskListQuery mirrors the query parameters of GET /api/tasks.
type TaskListQuery struct {
	Limit      *int
	Offset     int
	View       string
	Query      string
	Field      string
	Status     string
	SizeMin    *float64
	SizeMax    *float64
	DateFrom   string
	DateTo     string
	Sort       string
	Direction  string
	GroupBy    string
	Group      string
	Collection string
}

// TaskQuerySource is the task_store read dependency (A2). Handlers keep the
// frozen query parsing, auth, enrichment and ETag/304 semantics; the source
// supplies the SQL rows with task_store.page/selection/children semantics.
//
// ListTaskSummaries mirrors tasks.list_task_summaries: with a limit it returns
// the page object (items/total/limit/offset/metrics); without a limit it
// returns a bare []*OrderedMap of every stored summary, which is the shape the
// Python handler serialises for GET /api/tasks?view=all without limit.
type TaskQuerySource interface {
	ListTaskSummaries(q TaskListQuery) (any, error)
	TaskSelection(q TaskListQuery) (*OrderedMap, error)
	TaskChildren(taskID string) ([]*OrderedMap, error)
	TaskDetail(taskID string) (*OrderedMap, bool)
}

// DiscoverySource is the discovery read dependency (A4). Errors returned as
// HTTPError keep the Python status codes/details (422 selection, 502 source).
type DiscoverySource interface {
	Sources() (*OrderedMap, *HTTPError)
	Rankings(source string, period *string, refresh bool, user *User) (*OrderedMap, *HTTPError)
	FirstPage(source, period string) (*OrderedMap, *HTTPError)
	Discover(source string, period *string, refresh bool, user *User) (*OrderedMap, *HTTPError)
}

// ImageSearchSource is the image search read dependency (A3).
type ImageSearchSource interface {
	Status() *OrderedMap
	Query(content []byte, mime string) ([]any, *HTTPError)
	Thumbnail(imageID string) ([]byte, bool, *HTTPError)
}

const imageSearchMaxUpload = 8 * 1024 * 1024

var imageSearchMIME = map[string]bool{"image/jpeg": true, "image/png": true, "image/webp": true}

var taskViews = map[string]bool{"all": true, "manual": true, "overview": true}
var taskFields = map[string]bool{"all": true, "path": true, "title": true, "dvdid": true, "actress": true}
var taskSorts = map[string]bool{"created_at": true, "added_at": true, "updated_at": true, "publish_date": true}
var taskDirections = map[string]bool{"asc": true, "desc": true}
var taskGroupBys = map[string]bool{"": true, "library": true, "actress": true, "producer": true, "year": true, "series": true}
var taskCollections = map[string]bool{"": true, "collection": true, "not_collection": true, "unjudged": true}

func invalidQuery(field string) *HTTPError {
	return ErrHTTP(http.StatusUnprocessableEntity, "请求参数无效："+field)
}

func queryIntStrict(q url.Values, name string, def *int, min, max *int) (*int, *HTTPError) {
	raw, present := q[name]
	if !present || len(raw) == 0 || raw[0] == "" {
		return def, nil
	}
	value, err := strconv.Atoi(raw[0])
	if err != nil {
		return nil, invalidQuery(name)
	}
	if min != nil && value < *min {
		return nil, invalidQuery(name)
	}
	if max != nil && value > *max {
		return nil, invalidQuery(name)
	}
	return &value, nil
}

func queryFloatStrict(q url.Values, name string, min *float64) (*float64, *HTTPError) {
	raw, present := q[name]
	if !present || len(raw) == 0 || raw[0] == "" {
		return nil, nil
	}
	value, err := strconv.ParseFloat(raw[0], 64)
	if err != nil {
		return nil, invalidQuery(name)
	}
	if min != nil && value < *min {
		return nil, invalidQuery(name)
	}
	return &value, nil
}

func queryLiteral(q url.Values, name, def string, allowed map[string]bool) (string, *HTTPError) {
	raw, present := q[name]
	if !present || len(raw) == 0 {
		return def, nil
	}
	value := raw[0]
	if !allowed[value] {
		return "", invalidQuery(name)
	}
	return value, nil
}

func queryFloatDefault(q url.Values, name string, def float64) float64 {
	raw := q.Get(name)
	if raw == "" {
		return def
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return def
	}
	return value
}

func parseBoolQuery(q url.Values, name string, def bool) (bool, *HTTPError) {
	raw, present := q[name]
	if !present || len(raw) == 0 || raw[0] == "" {
		return def, nil
	}
	switch strings.ToLower(strings.TrimSpace(raw[0])) {
	case "true", "1", "on", "yes", "y", "t":
		return true, nil
	case "false", "0", "off", "no", "n", "f":
		return false, nil
	}
	return false, invalidQuery(name)
}

func maxInt(v int) *int { return &v }

func (s *Server) libraryLibraries() []Library {
	if s.lib == nil || s.lib.sources == nil {
		return nil
	}
	return s.lib.sources.Libraries()
}

// parseTaskListQuery validates GET /api/tasks parameters like the FastAPI signature.
func parseTaskListQuery(q url.Values) (TaskListQuery, *HTTPError) {
	var out TaskListQuery
	limit, err := queryIntStrict(q, "limit", nil, maxInt(1), maxInt(500))
	if err != nil {
		return out, err
	}
	offset, err := queryIntStrict(q, "offset", maxInt(0), maxInt(0), nil)
	if err != nil {
		return out, err
	}
	view, err := queryLiteral(q, "view", "all", taskViews)
	if err != nil {
		return out, err
	}
	field, err := queryLiteral(q, "field", "all", taskFields)
	if err != nil {
		return out, err
	}
	sizeMin, err := queryFloatStrict(q, "size_min", maxFloat(0))
	if err != nil {
		return out, err
	}
	sizeMax, err := queryFloatStrict(q, "size_max", maxFloat(0))
	if err != nil {
		return out, err
	}
	sortBy, err := queryLiteral(q, "sort", "created_at", taskSorts)
	if err != nil {
		return out, err
	}
	direction, err := queryLiteral(q, "direction", "desc", taskDirections)
	if err != nil {
		return out, err
	}
	groupBy, err := queryLiteral(q, "group_by", "", taskGroupBys)
	if err != nil {
		return out, err
	}
	collection, err := queryLiteral(q, "collection", "", taskCollections)
	if err != nil {
		return out, err
	}
	group := q.Get("group")
	if len([]rune(group)) > 500 {
		return out, invalidQuery("group")
	}
	out = TaskListQuery{
		Limit: limit, Offset: *offset, View: view, Query: q.Get("query"), Field: field,
		Status: q.Get("status"), SizeMin: sizeMin, SizeMax: sizeMax,
		DateFrom: q.Get("date_from"), DateTo: q.Get("date_to"),
		Sort: sortBy, Direction: direction, GroupBy: groupBy, Group: group,
		Collection: collection,
	}
	return out, nil
}

func maxFloat(v float64) *float64 { return &v }

// TasksHandler implements GET /api/tasks (view=overview is the cached library
// wall; all/manual delegate to A2).
func (s *Server) TasksHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	user, authErr := s.CurrentUser(r)
	if authErr != nil {
		return authErr
	}
	query, qErr := parseTaskListQuery(r.URL.Query())
	if qErr != nil {
		return qErr
	}
	if query.View == "overview" {
		refresh, rErr := parseBoolQuery(r.URL.Query(), "refresh", false)
		if rErr != nil {
			return rErr
		}
		if refresh {
			// Explicit user refresh (261 M-4): bypass the availability TTL for
			// this request; polling requests without refresh keep sharing it.
			s.lib.ClearAvailabilityCache()
		}
		limit := 24
		if query.Limit != nil {
			limit = *query.Limit
		}
		sortBy := query.Sort
		if sortBy == "created_at" {
			sortBy = "added_at"
		}
		opts := OverviewOptions{
			GroupBy: query.GroupBy, Group: query.Group, Query: query.Query,
			Sort: sortBy, Direction: query.Direction, Collection: query.Collection,
			Scope: user.Username + ":" + user.Role,
		}
		libraries := s.libraryLibraries()
		etag, payload := s.lib.OverviewPageJSON(limit, query.Offset, libraries, opts)
		ETagJSON(w, r, payload)
		_ = etag
		return nil
	}
	if s.Deps.TaskSource == nil {
		w.Header().Set("X-JavSP-Stub", "1")
		return ErrHTTP(http.StatusNotImplemented,
			"任务列表（view=all/manual）需由 A2 task_store 提供；请协调者 wiring Deps.TaskSource")
	}
	result, err := s.Deps.TaskSource.ListTaskSummaries(query)
	if err != nil {
		return ErrHTTP(http.StatusInternalServerError, "任务列表读取失败："+err.Error())
	}
	if s.Collection != nil {
		switch typed := result.(type) {
		case *OrderedMap:
			if typed != nil {
				if items := typed.List("items"); items != nil {
					page := make([]*OrderedMap, 0, len(items))
					for _, entry := range items {
						if obj, ok := entry.(*OrderedMap); ok {
							page = append(page, obj)
						}
					}
					_ = s.Collection.Enrich(page)
				}
			}
		case []*OrderedMap:
			_ = s.Collection.Enrich(typed)
		}
	}
	ETagJSON(w, r, DumpJSON(result))
	return nil
}

// TasksOverviewGroupsHandler implements GET /api/tasks/overview-groups.
func (s *Server) TasksOverviewGroupsHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	user, authErr := s.CurrentUser(r)
	if authErr != nil {
		return authErr
	}
	q := r.URL.Query()
	refresh, err := parseBoolQuery(q, "refresh", false)
	if err != nil {
		return err
	}
	if refresh {
		// Explicit user refresh (261 M-4): bypass the availability TTL so an
		// external deletion is visible immediately on overview-groups too.
		s.lib.ClearAvailabilityCache()
	}
	by, err := queryLiteral(q, "by", "all", map[string]bool{
		"all": true, "library": true, "actress": true, "producer": true, "year": true, "series": true,
	})
	if err != nil {
		return err
	}
	offset, err := queryIntStrict(q, "offset", maxInt(0), maxInt(0), nil)
	if err != nil {
		return err
	}
	limit, err := queryIntStrict(q, "limit", maxInt(24), maxInt(1), maxInt(120))
	if err != nil {
		return err
	}
	queryText := q.Get("query")
	if len([]rune(queryText)) > 200 {
		return invalidQuery("query")
	}
	actressScope, err := queryLiteral(q, "actress_scope", "existing", map[string]bool{"existing": true, "all": true})
	if err != nil {
		return err
	}
	group := q.Get("group")
	if len([]rune(group)) > 500 {
		return invalidQuery("group")
	}
	libraries := s.libraryLibraries()
	_, payload := s.lib.OverviewGroupsJSON(by, *offset, *limit, strings.TrimSpace(queryText), libraries,
		actressScope, strings.TrimSpace(group), user.Username+":"+user.Role)
	ETagJSON(w, r, payload)
	return nil
}

// TaskSelectionHandler implements GET /api/tasks/selection.
func (s *Server) TaskSelectionHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	if _, authErr := s.CurrentUser(r); authErr != nil {
		return authErr
	}
	q := r.URL.Query()
	view, err := queryLiteral(q, "view", "all", map[string]bool{"all": true, "manual": true})
	if err != nil {
		return err
	}
	field, err := queryLiteral(q, "field", "all", taskFields)
	if err != nil {
		return err
	}
	query := TaskListQuery{View: view, Query: q.Get("query"), Field: field, Status: q.Get("status")}
	if s.Deps.TaskSource == nil {
		w.Header().Set("X-JavSP-Stub", "1")
		return ErrHTTP(http.StatusNotImplemented, "任务选择集需由 A2 task_store 提供；请协调者 wiring Deps.TaskSource")
	}
	result, errSource := s.Deps.TaskSource.TaskSelection(query)
	if errSource != nil {
		return ErrHTTP(http.StatusInternalServerError, "任务选择读取失败："+errSource.Error())
	}
	WriteJSON(w, http.StatusOK, result)
	return nil
}

// TaskDetailContextSource is the optional request-context-aware extension of
// TaskQuerySource. wire's taskQuery implements it so the detail path can stop
// expensive still-gallery decoding when a client abandons the request. Sources
// that only implement TaskDetail keep working unchanged.
type TaskDetailContextSource interface {
	TaskDetailContext(ctx context.Context, taskID string) (*OrderedMap, bool)
}

// filmDetail mirrors server._film_detail: task/catalog lookup plus collection
// judgment enrichment. local_preview.decorate is a presentation hook left to
// the coordinator (documented gap). A nil item with nil error means the
// request context ended before the detail was ready; the handler writes
// nothing rather than a misleading 404/error.
func (s *Server) filmDetail(ctx context.Context, taskID string) (*OrderedMap, *HTTPError) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil, nil
	}
	if s.Deps.TaskSource == nil {
		return nil, ErrHTTP(http.StatusNotImplemented, "影片详情需由 A2 task_store 提供；请协调者 wiring Deps.TaskSource")
	}
	var item *OrderedMap
	var found bool
	if source, ok := s.Deps.TaskSource.(TaskDetailContextSource); ok {
		item, found = source.TaskDetailContext(ctx, taskID)
	} else {
		item, found = s.Deps.TaskSource.TaskDetail(taskID)
	}
	if ctx.Err() != nil {
		return nil, nil
	}
	if !found || item == nil {
		return nil, ErrHTTP(http.StatusNotFound, "任务不存在")
	}
	if s.Collection != nil {
		_ = s.Collection.Enrich([]*OrderedMap{item})
	}
	if ctx.Err() != nil {
		return nil, nil
	}
	if s.Deps.DetailDecorator != nil {
		s.Deps.DetailDecorator(item)
	}
	if ctx.Err() != nil {
		return nil, nil
	}
	return item, nil
}

// TaskDetailHandler implements GET /api/tasks/{task_id}.
func (s *Server) TaskDetailHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	user, authErr := s.CurrentUser(r)
	if authErr != nil {
		return authErr
	}
	taskID := r.PathValue("task_id")
	item, err := s.filmDetail(r.Context(), taskID)
	if err != nil {
		return err
	}
	if item == nil || r.Context().Err() != nil {
		return nil
	}
	// Task records keep the preset network/translation credentials for the
	// workers; only administrators may read them back through the API.
	if user == nil || user.Role != "admin" {
		item = redactConfig(item)
	}
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusOK, item)
	return nil
}

// TaskChildrenHandler implements GET /api/tasks/{task_id}/children.
func (s *Server) TaskChildrenHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	if _, authErr := s.CurrentUser(r); authErr != nil {
		return authErr
	}
	if s.Deps.TaskSource == nil {
		w.Header().Set("X-JavSP-Stub", "1")
		return ErrHTTP(http.StatusNotImplemented, "批次子任务需由 A2 task_store 提供；请协调者 wiring Deps.TaskSource")
	}
	items, err := s.Deps.TaskSource.TaskChildren(r.PathValue("task_id"))
	if err != nil {
		return ErrHTTP(http.StatusInternalServerError, "批次子任务读取失败："+err.Error())
	}
	list := make([]any, len(items))
	for i, item := range items {
		list[i] = item
	}
	WriteJSON(w, http.StatusOK, NewOrderedMap().Set("items", list).Set("total", len(items)))
	return nil
}

// CollectionRulesHandler implements GET /api/library/collection/rules.
func (s *Server) CollectionRulesHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	if _, authErr := s.CurrentUser(r); authErr != nil {
		return authErr
	}
	WriteJSON(w, http.StatusOK, s.Collection.PublicRules())
	return nil
}

// UpdateCollectionRulesHandler implements PUT /api/library/collection/rules.
func (s *Server) UpdateCollectionRulesHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	if _, authErr := s.RequireAdmin(r); authErr != nil {
		return authErr
	}
	body, err := jsonBody(r)
	if err != nil {
		return ErrHTTP(http.StatusUnprocessableEntity, "请求内容格式无效")
	}
	// CollectionRulesBody excludes None fields before parsing.
	clean := NewOrderedMap()
	for _, key := range body.Keys() {
		if value, _ := body.Get(key); value != nil {
			clean.Set(key, value)
		}
	}
	rules, err := s.Collection.SaveRules(clean)
	if err != nil {
		return ErrHTTP(http.StatusBadRequest, err.Error())
	}
	WriteJSON(w, http.StatusOK, NewOrderedMap().Set("ok", true).Set("rules", rules.Public()))
	return nil
}

// RecomputeLibraryCollectionHandler implements POST /api/library/collection/recompute.
func (s *Server) RecomputeLibraryCollectionHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	if _, authErr := s.RequireOperator(r); authErr != nil {
		return authErr
	}
	items, _ := s.lib.sources.Catalog()
	updated, err := s.Collection.RecomputeAll(items)
	if err != nil {
		return ErrHTTP(http.StatusInternalServerError, err.Error())
	}
	WriteJSON(w, http.StatusOK, NewOrderedMap().
		Set("updated", updated).
		Set("collection_rules", s.Collection.PublicRules()))
	return nil
}

// DiscoverySourcesHandler implements GET /api/discovery/sources.
func (s *Server) DiscoverySourcesHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	if _, authErr := s.CurrentUser(r); authErr != nil {
		return authErr
	}
	if s.Deps.DiscoverySource == nil {
		w.Header().Set("X-JavSP-Stub", "1")
		return ErrHTTP(http.StatusNotImplemented, "榜单源需由 A4 discovery 提供；请协调者 wiring Deps.DiscoverySource")
	}
	payload, err := s.Deps.DiscoverySource.Sources()
	if err != nil {
		return err
	}
	WriteJSON(w, http.StatusOK, payload)
	return nil
}

func parseRankingParams(r *http.Request) (source string, period *string, refresh bool, err *HTTPError) {
	q := r.URL.Query()
	source = q.Get("source")
	if source == "" {
		source = "javdb"
	}
	if len([]rune(source)) > 200 {
		return "", nil, false, invalidQuery("source")
	}
	if raw, present := q["period"]; present && len(raw) > 0 && raw[0] != "" {
		if len([]rune(raw[0])) > 32 {
			return "", nil, false, invalidQuery("period")
		}
		value := raw[0]
		period = &value
	}
	refresh, err = parseBoolQuery(q, "refresh", false)
	return source, period, refresh, err
}

// DiscoveryRankingsHandler implements GET /api/discovery/rankings.
func (s *Server) DiscoveryRankingsHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	user, authErr := s.CurrentUser(r)
	if authErr != nil {
		return authErr
	}
	source, period, refresh, err := parseRankingParams(r)
	if err != nil {
		return err
	}
	if s.Deps.DiscoverySource == nil {
		w.Header().Set("X-JavSP-Stub", "1")
		return ErrHTTP(http.StatusNotImplemented, "榜单读取需由 A4 discovery 提供；请协调者 wiring Deps.DiscoverySource")
	}
	payload, apiErr := s.Deps.DiscoverySource.Rankings(source, period, refresh, user)
	if apiErr != nil {
		return apiErr
	}
	WriteJSON(w, http.StatusOK, payload)
	return nil
}

// DiscoveryFirstPageHandler implements GET /api/discovery/rankings/first-page.
func (s *Server) DiscoveryFirstPageHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	if _, authErr := s.CurrentUser(r); authErr != nil {
		return authErr
	}
	q := r.URL.Query()
	source := q.Get("source")
	if source == "" {
		source = "javdb"
	}
	if len([]rune(source)) > 200 {
		return invalidQuery("source")
	}
	period := q.Get("period")
	if period == "" {
		period = "monthly"
	}
	if len([]rune(period)) > 32 {
		return invalidQuery("period")
	}
	if s.Deps.DiscoverySource == nil {
		w.Header().Set("X-JavSP-Stub", "1")
		return ErrHTTP(http.StatusNotImplemented, "榜单首页快照需由 A4 discovery 提供；请协调者 wiring Deps.DiscoverySource")
	}
	payload, apiErr := s.Deps.DiscoverySource.FirstPage(source, period)
	if apiErr != nil {
		return apiErr
	}
	WriteJSON(w, http.StatusOK, payload)
	return nil
}

// DiscoveryHandler implements GET /api/discovery.
func (s *Server) DiscoveryHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	user, authErr := s.CurrentUser(r)
	if authErr != nil {
		return authErr
	}
	source, period, refresh, err := parseRankingParams(r)
	if err != nil {
		return err
	}
	if s.Deps.DiscoverySource == nil {
		w.Header().Set("X-JavSP-Stub", "1")
		return ErrHTTP(http.StatusNotImplemented, "发现页聚合需由 A4 discovery 提供；请协调者 wiring Deps.DiscoverySource")
	}
	payload, apiErr := s.Deps.DiscoverySource.Discover(source, period, refresh, user)
	if apiErr != nil {
		return apiErr
	}
	WriteJSON(w, http.StatusOK, payload)
	return nil
}

// imageSearchDisabled reports whether the image-search source implements the
// optional enable gate and is currently off. Sources without the gate keep
// their original behaviour (tests/stubs and the always-on ImageIndex).
func imageSearchDisabled(source ImageSearchSource) bool {
	if gate, ok := source.(interface{ Enabled() bool }); ok {
		return !gate.Enabled()
	}
	return false
}

// ImageSearchStatusHandler implements GET /api/image-search/status.
func (s *Server) ImageSearchStatusHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	if _, authErr := s.CurrentUser(r); authErr != nil {
		return authErr
	}
	if s.Deps.ImageSearch == nil {
		return ErrHTTP(http.StatusServiceUnavailable, "图片索引正在启动，请稍后重试")
	}
	if imageSearchDisabled(s.Deps.ImageSearch) {
		return ErrHTTP(http.StatusNotFound, "以图搜片未启用，请在系统设置中启用")
	}
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusOK, s.Deps.ImageSearch.Status())
	return nil
}

// ImageSearchQueryHandler implements POST /api/image-search/query with the
// exact error statuses and Chinese details of image_search_api.query_image.
func (s *Server) ImageSearchQueryHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	if _, authErr := s.CurrentUser(r); authErr != nil {
		return authErr
	}
	source := s.Deps.ImageSearch
	if source == nil {
		return ErrHTTP(http.StatusServiceUnavailable, "图片索引正在启动，请稍后重试")
	}
	if imageSearchDisabled(source) {
		return ErrHTTP(http.StatusNotFound, "以图搜片未启用，请在系统设置中启用")
	}
	state := source.Status()
	if state == nil || !Truthy(mustGet(state, "ready")) {
		detail := ""
		if state != nil {
			detail = state.String("detail")
		}
		if detail == "" {
			detail = "图片索引尚未就绪，请稍后重试"
		}
		return ErrHTTP(http.StatusServiceUnavailable, detail)
	}
	mime := strings.ToLower(strings.TrimSpace(strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0]))
	if !imageSearchMIME[mime] {
		return ErrHTTP(http.StatusUnsupportedMediaType, "仅支持 JPEG、PNG 或 WebP 图片")
	}
	if length := r.Header.Get("Content-Length"); length != "" && isASCIIDigits(length) {
		if len(length) > 12 {
			return ErrHTTP(http.StatusRequestEntityTooLarge, "图片不能超过 8 MiB")
		}
		if value, err := strconv.ParseInt(length, 10, 64); err == nil && value > imageSearchMaxUpload {
			return ErrHTTP(http.StatusRequestEntityTooLarge, "图片不能超过 8 MiB")
		}
	}
	content, bodyErr := readBodyWithTimeout(r, imageSearchMaxUpload, 15*time.Second)
	if bodyErr != nil {
		var tooLarge *bodyTooLargeError
		if errors.As(bodyErr, &tooLarge) {
			return ErrHTTP(http.StatusRequestEntityTooLarge, "图片不能超过 8 MiB")
		}
		return ErrHTTP(http.StatusRequestTimeout, "上传超时，请重新提交图片")
	}
	matches, apiErr := source.Query(content, mime)
	if apiErr != nil {
		return apiErr
	}
	if matches == nil {
		matches = []any{}
	}
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusOK, NewOrderedMap().Set("results", matches))
	return nil
}

func isASCIIDigits(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

type bodyTooLargeError struct{}

func (*bodyTooLargeError) Error() string { return "body too large" }

// readBodyWithTimeout reads the request body enforcing MAX_UPLOAD and the
// fail_after(15) budget from image_search_api.query_image.
func readBodyWithTimeout(r *http.Request, limit int64, timeout time.Duration) ([]byte, error) {
	if r.Body == nil {
		return []byte{}, nil
	}
	type result struct {
		data []byte
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		content := make([]byte, 0, 8192)
		buf := make([]byte, 32*1024)
		reader := r.Body
		for {
			n, err := reader.Read(buf)
			if n > 0 {
				if int64(len(content)+n) > limit {
					ch <- result{nil, &bodyTooLargeError{}}
					return
				}
				content = append(content, buf[:n]...)
			}
			if err != nil {
				if err.Error() == "EOF" {
					ch <- result{content, nil}
					return
				}
				ch <- result{content, nil}
				return
			}
		}
	}()
	ctx := r.Context()
	_ = ctx
	select {
	case out := <-ch:
		return out.data, out.err
	case <-time.After(timeout):
		return nil, context.DeadlineExceeded
	}
}

var imageIDPattern = func(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// ImageSearchImageHandler implements GET /api/image-search/images/{image_id}.
func (s *Server) ImageSearchImageHandler(w http.ResponseWriter, r *http.Request) *HTTPError {
	if _, authErr := s.CurrentUser(r); authErr != nil {
		return authErr
	}
	imageID := r.PathValue("image_id")
	if !imageIDPattern(imageID) {
		return ErrHTTP(http.StatusUnprocessableEntity, "图片 ID 无效")
	}
	source := s.Deps.ImageSearch
	if source == nil {
		return ErrHTTP(http.StatusServiceUnavailable, "图片索引正在启动，请稍后重试")
	}
	if imageSearchDisabled(source) {
		return ErrHTTP(http.StatusNotFound, "以图搜片未启用，请在系统设置中启用")
	}
	state := source.Status()
	if state == nil || !Truthy(mustGet(state, "ready")) {
		return ErrHTTP(http.StatusServiceUnavailable, "图片索引尚未就绪")
	}
	content, found, apiErr := source.Thumbnail(imageID)
	if apiErr != nil {
		return apiErr
	}
	if !found {
		return ErrHTTP(http.StatusNotFound, "匹配图片已失效")
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(content)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(content)
	return nil
}
