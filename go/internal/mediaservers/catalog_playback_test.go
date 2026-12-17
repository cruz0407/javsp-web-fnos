package mediaservers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"javsp-go/internal/artwork"
	"javsp-go/internal/httpsrv"
)

// Compile-time adapter checks: the coordinator can pass *Service directly to
// httpsrv LibrarySources (three methods) and artwork Deps.Media/Playback.
var (
	_ interface {
		MediaCatalog() ([]*httpsrv.OrderedMap, []string)
		MediaRevision() string
		Libraries() []httpsrv.Library
	} = (*Service)(nil)
	_ artwork.MediaPlayback = (*Service)(nil)
	_ artwork.MediaArtwork  = (*Service)(nil)
)

type clockBox struct {
	mu      sync.Mutex
	current time.Time
}

func newClockBox() *clockBox {
	return &clockBox{current: time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)}
}

func (c *clockBox) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.current
}

func (c *clockBox) advance(d time.Duration) {
	c.mu.Lock()
	c.current = c.current.Add(d)
	c.mu.Unlock()
}

func mediaHash(serverID, itemID string) string {
	sum := sha256.Sum256([]byte(serverID + ":" + itemID))
	return hex.EncodeToString(sum[:])[:24]
}

func saveTestServers(t *testing.T, service *Service, servers ...Server) {
	t.Helper()
	if err := service.store.SaveMediaServers(servers); err != nil {
		t.Fatal(err)
	}
}

func jsonField(t *testing.T, value any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func orderedField(t *testing.T, m *httpsrv.OrderedMap, key string) *httpsrv.OrderedMap {
	t.Helper()
	value := m.Map(key)
	if value == nil {
		t.Fatalf("missing ordered field %q", key)
	}
	return value
}

func TestCatalogMoviesSummaryOrderAndCache(t *testing.T) {
	fake := newFakeMedia(t)
	fake.json("GET /Library/VirtualFolders", 200, `{"Items":[
		{"ItemId":"lib1","Name":"Movies","Locations":["/media/lib1"]},
		{"ItemId":"lib2","Name":"Other","Locations":["/media/lib2"]}
	]}`)
	page1 := `{"Items":[
		{"Id":"101","Name":"ABP-123 Title","Path":"/media/lib1/ABP-123/movie.mp4","Overview":"Plot A",
		 "People":[{"Name":"Alice","Type":"Actor"},{"Name":"Bob","Type":"Actor"},{"Name":"Dir","Type":"Director"},{"Name":"Other","Type":"Producer"}],
		 "Studios":[{"Name":"Studio A"},{"Name":"Studio B"}],"ProviderIds":{},"SeriesName":" Series A ",
		 "PremiereDate":"2023-05-01T00:00:00Z","DateCreated":"2022-01-02T03:04:05Z","DateLastSaved":"2022-02-03T04:05:06Z",
		 "ImageTags":{"Primary":"tag"},"BackdropImageTags":["b1","b2"]},
		{"Id":"102","Name":"FC2 PPV 1234567","Path":"/media/lib1/FC2/movie.mp4",
		 "ProviderIds":{"JavSPDVDID":"XYZ-999","JavSPPublisher":"Pub"},"ProductionYear":2020,
		 "Overview":"","People":[],"Studios":[],"ImageTags":{},"BackdropImageTags":[]}
	],"TotalRecordCount":3}`
	page2 := `{"Items":[
		{"Id":"103","Name":"No Provider","Path":"/media/lib1/FC2-PPV-7654321/movie.mp4","ProviderIds":{"JavSPDVDID":""},"PremiereDate":"","ProductionYear":0}
	],"TotalRecordCount":3}`
	fake.set("GET /Items", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("StartIndex") {
		case "0":
			_, _ = io.WriteString(w, page1)
		case "2":
			_, _ = io.WriteString(w, page2)
		default:
			_, _ = io.WriteString(w, `{"Items":[],"TotalRecordCount":0}`)
		}
	})

	clock := newClockBox()
	dir := t.TempDir()
	service := New(Deps{DataDir: dir, IsDocker: testZeroBool(), Now: clock.now})
	saveTestServers(t, service, Server{ID: "srv1", Name: "Emby", Type: "emby", URL: fake.URL(), APIKey: "key", Libraries: []string{"lib1"}})

	if rev := service.MediaRevision(); rev != "0" {
		t.Fatalf("initial revision %s", rev)
	}
	movies, errorsList := service.MediaCatalog()
	if len(errorsList) != 0 {
		t.Fatalf("errors %v", errorsList)
	}
	if len(movies) != 3 {
		t.Fatalf("movies %d", len(movies))
	}
	revAfter := service.MediaRevision()
	if revAfter == "0" {
		t.Fatal("revision not bumped")
	}

	// Request query order/encoding matches requests over a Python dict.
	calls := fake.calls()
	var itemCalls []mediaRequest
	for _, call := range calls {
		if call.Path == "/Items" {
			itemCalls = append(itemCalls, call)
		}
	}
	if len(itemCalls) != 2 {
		t.Fatalf("items calls %+v", calls)
	}
	wantQuery := "ParentId=lib1&Recursive=true&IncludeItemTypes=Movie&Fields=Path%2CPeople%2CStudios%2CDateCreated%2CDateLastSaved%2CProviderIds%2COverview&StartIndex=0&Limit=1000&EnableTotalRecordCount=true"
	if itemCalls[0].RawQuery != wantQuery {
		t.Fatalf("query\n%s\nwant\n%s", itemCalls[0].RawQuery, wantQuery)
	}
	if !strings.Contains(itemCalls[1].RawQuery, "StartIndex=2") {
		t.Fatalf("second page query %s", itemCalls[1].RawQuery)
	}
	if itemCalls[0].Header.Get("X-Emby-Token") != "key" {
		t.Fatalf("items headers %+v", itemCalls[0].Header)
	}

	first := movies[0]
	wantKeys := []string{"id", "name", "title", "file_name", "input_directory", "status", "source", "task_type",
		"created_at", "added_at", "updated_at", "preset_name", "cover_count", "fanart_count", "log_entries",
		"log_tail", "media_reference", "library_keys", "progress"}
	if strings.Join(first.Keys(), ",") != strings.Join(wantKeys, ",") {
		t.Fatalf("keys %v", first.Keys())
	}
	if first.String("id") != "media-"+mediaHash("srv1", "101") || first.String("name") != "ABP-123 Title" ||
		first.String("title") != "ABP-123 Title" || first.String("file_name") != "movie.mp4" ||
		first.String("input_directory") != "/media/lib1/ABP-123/movie.mp4" || first.String("status") != "succeeded" ||
		first.String("source") != "media" || first.String("task_type") != "media" ||
		first.String("created_at") != "2022-01-02T03:04:05Z" || first.String("added_at") != "2022-01-02T03:04:05Z" ||
		first.String("updated_at") != "2022-02-03T04:05:06Z" || first.String("preset_name") != "Emby · Movies" {
		t.Fatalf("first scalar fields %v", jsonField(t, first))
	}
	if first.String("cover_count") != "1" || first.String("fanart_count") != "2" {
		t.Fatalf("counts %v", jsonField(t, first))
	}
	if entries := first.List("log_entries"); entries == nil || len(entries) != 0 {
		t.Fatalf("log_entries %v", first.List("log_entries"))
	}
	reference := orderedField(t, first, "media_reference")
	if strings.Join(reference.Keys(), ",") != "server_id,library_id,item_id" ||
		reference.String("server_id") != "srv1" || reference.String("library_id") != "lib1" || reference.String("item_id") != "101" {
		t.Fatalf("reference %v", jsonField(t, reference))
	}
	if keys := first.List("library_keys"); len(keys) != 1 || keys[0] != "srv1:lib1" {
		t.Fatalf("library_keys %v", keys)
	}
	progress := orderedField(t, first, "progress")
	if strings.Join(progress.Keys(), ",") != "metadata,output,images" {
		t.Fatalf("progress keys %v", progress.Keys())
	}
	metadata := orderedField(t, progress, "metadata")
	if strings.Join(metadata.Keys(), ",") != "dvdid,title,plot,actress,director,producer,publisher,series,publish_date" {
		t.Fatalf("metadata keys %v", metadata.Keys())
	}
	if metadata.String("dvdid") != "ABP-123" || metadata.String("plot") != "Plot A" ||
		metadata.String("director") != "Dir" || metadata.String("producer") != "Studio A / Studio B" ||
		metadata.String("publisher") != "" || metadata.String("series") != "Series A" ||
		metadata.String("publish_date") != "2023-05-01" {
		t.Fatalf("metadata %v", jsonField(t, metadata))
	}
	if actress := metadata.List("actress"); len(actress) != 2 || actress[0] != "Alice" || actress[1] != "Bob" {
		t.Fatalf("actress %v", actress)
	}
	output := orderedField(t, progress, "output")
	if output.String("save_dir") != "/media/lib1/ABP-123" {
		t.Fatalf("output %v", jsonField(t, output))
	}
	if images := orderedField(t, progress, "images"); images.Len() != 0 {
		t.Fatalf("images %v", images.Keys())
	}

	second := movies[1]
	if second.String("id") != "media-"+mediaHash("srv1", "102") {
		t.Fatalf("second id %v", second.String("id"))
	}
	secondMeta := orderedField(t, orderedField(t, second, "progress"), "metadata")
	if secondMeta.String("dvdid") != "XYZ-999" || secondMeta.String("publisher") != "Pub" ||
		secondMeta.String("publish_date") != "2020" || len(secondMeta.List("actress")) != 0 ||
		secondMeta.String("director") != "" || secondMeta.String("producer") != "" || secondMeta.String("series") != "" {
		t.Fatalf("second metadata %v", jsonField(t, secondMeta))
	}
	if second.String("cover_count") != "0" || second.String("fanart_count") != "0" {
		t.Fatalf("second counts %v", jsonField(t, second))
	}
	if orderedField(t, orderedField(t, second, "progress"), "output").String("save_dir") != "/media/lib1/FC2" {
		t.Fatalf("second save_dir")
	}

	third := movies[2]
	thirdMeta := orderedField(t, orderedField(t, third, "progress"), "metadata")
	if thirdMeta.String("dvdid") != "FC2-7654321" || thirdMeta.String("publish_date") != "" {
		t.Fatalf("third metadata %v", jsonField(t, thirdMeta))
	}

	// Cached reads: no new requests, revision unchanged, catalog_task finds by id.
	beforeCalls := len(fake.calls())
	moviesAgain, _ := service.MediaCatalog()
	if len(moviesAgain) != 3 || len(fake.calls()) != beforeCalls {
		t.Fatalf("cached read hit network: calls %d -> %d", beforeCalls, len(fake.calls()))
	}
	if service.MediaRevision() != revAfter {
		t.Fatal("cached read bumped revision")
	}
	task := service.CatalogTask("media-" + mediaHash("srv1", "101"))
	if task == nil || task.String("id") != "media-"+mediaHash("srv1", "101") {
		t.Fatalf("catalog task %v", task)
	}
	if service.CatalogTask("media-missing") != nil || service.CatalogTask("task-1") != nil {
		t.Fatal("catalog task should be nil")
	}
	if len(fake.calls()) != beforeCalls {
		t.Fatalf("catalog task hit network: %+v", fake.calls()[beforeCalls:])
	}

	// TTL expiry triggers a refresh and bumps the revision.
	clock.advance(301 * time.Second)
	beforeCalls = len(fake.calls())
	moviesAgain, _ = service.MediaCatalog()
	if len(moviesAgain) != 3 || len(fake.calls()) == beforeCalls {
		t.Fatalf("expired cache did not refresh")
	}
	if service.MediaRevision() == revAfter {
		t.Fatal("refresh did not bump revision")
	}

	// A failed refresh keeps the previous good snapshot and reports the error.
	clock.advance(301 * time.Second)
	fake.json("GET /Items", 500, `{}`)
	moviesAgain, errorsList = service.MediaCatalog()
	if len(errorsList) != 1 || errorsList[0] != "Emby：HTTP 500：请检查服务地址与权限" {
		t.Fatalf("failure errors %v", errorsList)
	}
	if len(moviesAgain) != 3 {
		t.Fatalf("previous snapshot dropped: %d", len(moviesAgain))
	}
	// Within the 60s failure window no new upstream call happens.
	beforeCalls = len(fake.calls())
	_, errorsList = service.MediaCatalog()
	if len(errorsList) != 1 || len(fake.calls()) != beforeCalls {
		t.Fatalf("failure cache window failed: calls %+v errors %v", fake.calls()[beforeCalls:], errorsList)
	}
}

func TestCatalogMoviesFailureWithoutCacheAndLibSelection(t *testing.T) {
	fake := newFakeMedia(t)
	fake.json("GET /Library/VirtualFolders", 200, `{"Items":[
		{"ItemId":"lib1","Name":"Movies","Locations":["/media/lib1"]},
		{"ItemId":"lib2","Name":"Other","Locations":["/media/lib2"]}
	]}`)
	fake.set("GET /Items", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ParentId") == "lib2" {
			_, _ = io.WriteString(w, `{"Items":[{"Id":"201","Name":"LIB2-01","Path":"/media/lib2/x.mp4"}],"TotalRecordCount":1}`)
			return
		}
		_, _ = io.WriteString(w, `{"Items":[{"Id":"101","Name":"LIB1-01","Path":"/media/lib1/x.mp4"}],"TotalRecordCount":1}`)
	})
	service := New(Deps{DataDir: t.TempDir(), IsDocker: testZeroBool()})
	saveTestServers(t, service, Server{ID: "srv1", Name: "Emby", Type: "emby", URL: fake.URL(), APIKey: "key"})
	movies, errorsList := service.MediaCatalog()
	if len(errorsList) != 0 || len(movies) != 2 {
		t.Fatalf("all libraries: %v %v", errorsList, movies)
	}
	for _, call := range fake.calls() {
		if call.Path == "/Items" && !strings.Contains(call.RawQuery, "ParentId=lib1") && !strings.Contains(call.RawQuery, "ParentId=lib2") {
			t.Fatalf("unexpected parent call %s", call.RawQuery)
		}
	}

	// No cache + failing read yields empty movies and one error.
	fake2 := newFakeMedia(t)
	fake2.json("GET /Library/VirtualFolders", 500, `{}`)
	service2 := New(Deps{DataDir: t.TempDir(), IsDocker: testZeroBool()})
	saveTestServers(t, service2, Server{ID: "srv1", Name: "Emby", Type: "emby", URL: fake2.URL(), APIKey: "key"})
	movies, errorsList = service2.MediaCatalog()
	if len(movies) != 0 || len(errorsList) != 1 || errorsList[0] != "Emby：HTTP 500：请检查服务地址与权限" {
		t.Fatalf("no cache failure %v %v", movies, errorsList)
	}

	// Servers without url or api_key are ignored.
	service3 := New(Deps{DataDir: t.TempDir(), IsDocker: testZeroBool()})
	saveTestServers(t, service3,
		Server{ID: "a", Name: "NoURL", Type: "emby", URL: "", APIKey: "k"},
		Server{ID: "b", Name: "NoKey", Type: "emby", URL: fake2.URL(), APIKey: ""})
	movies, errorsList = service3.MediaCatalog()
	if len(movies) != 0 || len(errorsList) != 0 || len(fake2.calls()) != 1 {
		t.Fatalf("ignored servers: %v %v calls %d", movies, errorsList, len(fake2.calls()))
	}
}

func TestLibrariesOverviewAndLocalRoots(t *testing.T) {
	fake := newFakeMedia(t)
	fake.json("GET /Library/VirtualFolders", 200, `{"Items":[
		{"ItemId":"lib1","Name":"Movies","Locations":["/media/movies"]},
		{"ItemId":"lib2","Name":"TV","Locations":["/media/tv"]}
	]}`)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "path-mappings.json"), []byte(`{"mappings":[
		{"id":"m1","source_path":"/media","target_path":"/local/media"},
		{"id":"m2","source_path":"/media/movies","target_path":"/local/movies"}
	]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	clock := newClockBox()
	service := New(Deps{DataDir: dir, IsDocker: testZeroBool(), Now: clock.now})
	saveTestServers(t, service, Server{ID: "srv1", Name: "Emby", Type: "emby", URL: fake.URL(), APIKey: "k", Libraries: []string{"lib1"}})

	libraries := service.Libraries()
	if len(libraries) != 1 {
		t.Fatalf("libraries %+v", libraries)
	}
	lib := libraries[0]
	if lib.Key != "srv1:lib1" || lib.Name != "Movies" || lib.Server != "Emby" {
		t.Fatalf("library %+v", lib)
	}
	wantRoots := []string{"/media/movies", "/local/media/movies", "/local/movies"}
	if strings.Join(lib.Roots, ",") != strings.Join(wantRoots, ",") {
		t.Fatalf("roots %v want %v", lib.Roots, wantRoots)
	}
	// Cached read: no new request.
	before := len(fake.calls())
	_ = service.Libraries()
	if len(fake.calls()) != before {
		t.Fatalf("library cache missed: %d -> %d", before, len(fake.calls()))
	}

	// Failure after expiry serves the last good list.
	clock.advance(301 * time.Second)
	fake.json("GET /Library/VirtualFolders", 500, `{}`)
	libraries = service.Libraries()
	if len(libraries) != 1 || libraries[0].Key != "srv1:lib1" {
		t.Fatalf("fallback libraries %+v", libraries)
	}

	// Unselected server lists every library.
	saveTestServers(t, service, Server{ID: "srv1", Name: "Emby", Type: "emby", URL: fake.URL(), APIKey: "k"})
	fake.json("GET /Library/VirtualFolders", 200, `{"Items":[
		{"ItemId":"lib1","Name":"Movies","Locations":["/media/movies"]},
		{"ItemId":"lib2","Name":"TV","Locations":["/media/tv"]}
	]}`)
	libraries = service.Libraries()
	if len(libraries) != 2 || libraries[0].Key != "srv1:lib1" || libraries[1].Key != "srv1:lib2" {
		t.Fatalf("all libraries %+v", libraries)
	}
	if strings.Join(libraries[1].Roots, ",") != "/media/tv,/local/media/tv" {
		t.Fatalf("tv roots %v", libraries[1].Roots)
	}

	// localRoots details.
	mappings := []PathMapping{
		{SourcePath: "/media/movies/", TargetPath: "/media/movies"},
		{SourcePath: "c:/media", TargetPath: "D:/local"},
	}
	if roots := localRoots("/media/movies/", mappings); strings.Join(roots, ",") != "/media/movies" {
		t.Fatalf("dedupe roots %v", roots)
	}
	if roots := localRoots("C:\\Media\\Movies", mappings); strings.Join(roots, ",") != "C:/Media/Movies,D:/local/Movies" {
		t.Fatalf("windows roots %v", roots)
	}
	if roots := localRoots("", mappings); len(roots) != 0 {
		t.Fatalf("empty root %v", roots)
	}
}

func TestPlaybackLinksSessionsAndSeek(t *testing.T) {
	fake := newFakeMedia(t)
	fake.json("GET /Library/VirtualFolders", 200, `{"Items":[
		{"ItemId":"lib1","Name":"Movies","Locations":["/media/movies"]},
		{"ItemId":"lib2","Name":"Other","Locations":["/other"]}
	]}`)
	fake.set("GET /Items", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("ParentId") {
		case "lib1":
			if r.URL.Query().Get("SearchTerm") == "ZZZ-777" {
				_, _ = io.WriteString(w, `{"Items":[{"Id":"item-token","Path":"/media/movies/odd/random.mp4","Name":"zzz 777 special"}]}`)
				return
			}
			_, _ = io.WriteString(w, `{"Items":[{"Id":"item-1","Path":"/media/movies/Film/file.mp4","Name":"Film"}]}`)
		case "lib2":
			_, _ = io.WriteString(w, `{"Items":[{"Id":"item-2","Path":"/other/Film2/file.mp4","Name":"Film2"}]}`)
		default:
			_, _ = io.WriteString(w, `{"Items":[]}`)
		}
	})
	fake.json("GET /System/Info", 200, `{"Id":"server-info-1"}`)
	sessionsJSON := `[
		{"Id":"s1","SupportsRemoteControl":true,"Capabilities":{"SupportsMediaControl":true,"PlayableMediaTypes":["Video"]},"Client":"Web","DeviceName":"TV","UserName":"u","LastActivityDate":"2026-01-01T00:00:00Z"},
		{"Id":"s2","SupportsRemoteControl":false},
		{"Id":"s3","Capabilities":{"SupportsMediaControl":false}},
		{"Id":"s4","Capabilities":{"PlayableMediaTypes":["Audio"]}},
		{"Id":"s5","Capabilities":{"PlayableMediaTypes":["Video"]},"DeviceName":"Phone"},
		{"Id":"s1","Client":"Dup"},
		{"Id":"","Client":"Empty"}
	]`
	fake.json("GET /Sessions", 200, sessionsJSON)
	fake.set("POST /Sessions/s1/Playing", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "") })

	dir := t.TempDir()
	service := New(Deps{DataDir: dir, IsDocker: testZeroBool()})
	server := Server{ID: "srv1", Name: "My Emby", Type: "emby", URL: fake.URL(), ExternalURL: "https://media.example.com/emby/web/index.html", APIKey: "k", Libraries: []string{"lib1", "lib2"}}
	saveTestServers(t, service, server)

	task := map[string]any{
		"progress": map[string]any{
			"output":   map[string]any{"save_dir": "/media/movies/Film/"},
			"metadata": map[string]any{"dvdid": "ABC-123"},
		},
	}
	ctx := context.Background()
	links, err := service.PlaybackLinks(ctx, task)
	if err != nil {
		t.Fatalf("playback links: %v", err)
	}
	if len(links) != 1 {
		t.Fatalf("links %+v", links)
	}
	link := links[0].(*httpsrv.OrderedMap)
	if strings.Join(link.Keys(), ",") != "name,url" {
		t.Fatalf("link keys %v", link.Keys())
	}
	wantURL := "https://media.example.com/emby/web/index.html#!/item?id=item-1&serverId=server-info-1"
	if link.String("name") != "My Emby · Movies" || link.String("url") != wantURL {
		t.Fatalf("link %v", jsonField(t, link))
	}
	// Search query order/encoding.
	var searchCall *mediaRequest
	var infoCalls int
	for index := range fake.calls() {
		call := fake.calls()[index]
		if call.Path == "/Items" && strings.Contains(call.RawQuery, "SearchTerm=ABC-123") {
			searchCall = &call
		}
		if call.Path == "/System/Info" {
			infoCalls++
		}
	}
	wantSearch := "ParentId=lib1&Recursive=true&IncludeItemTypes=Movie&SearchTerm=ABC-123&Fields=Path%2CProviderIds&Limit=100"
	if searchCall == nil || searchCall.RawQuery != wantSearch {
		t.Fatalf("search call %+v", searchCall)
	}
	if infoCalls != 1 {
		t.Fatalf("system info calls %d", infoCalls)
	}

	// Second call is fully cached (no upstream calls at all).
	before := len(fake.calls())
	links, err = service.PlaybackLinks(ctx, task)
	if err != nil || len(links) != 1 {
		t.Fatalf("cached links %v err %v", links, err)
	}
	if len(fake.calls()) != before {
		t.Fatalf("playback cache missed: %+v", fake.calls()[before:])
	}

	// Jellyfin builds the /web/#/details URL.
	saveTestServers(t, service, server)
	updated := server
	updated.Type = "jellyfin"
	saveTestServers(t, service, updated)
	links, err = service.PlaybackLinks(ctx, task)
	if err != nil || len(links) != 1 {
		t.Fatalf("jellyfin links %v err %v", links, err)
	}
	jelly := links[0].(*httpsrv.OrderedMap)
	if jelly.String("url") != "https://media.example.com/emby/web/#/details?id=item-1&serverId=server-info-1" {
		t.Fatalf("jellyfin url %q", jelly.String("url"))
	}

	// Token search fallback when the exact folder does not match.
	tokenTask := map[string]any{
		"progress": map[string]any{
			"output":   map[string]any{"save_dir": "/media/movies/other"},
			"metadata": map[string]any{"dvdid": "ZZZ-777"},
		},
	}
	links, err = service.PlaybackLinks(ctx, tokenTask)
	if err != nil || len(links) != 1 {
		t.Fatalf("token links %v err %v", links, err)
	}
	if !strings.Contains(links[0].(*httpsrv.OrderedMap).String("url"), "id=item-token") {
		t.Fatalf("token url %v", jsonField(t, links[0]))
	}

	// Reference path: skips /Items and uses the stored library/item ids.
	fake.resetCalls()
	refTask := map[string]any{
		"progress":        map[string]any{},
		"media_reference": map[string]any{"server_id": "srv1", "library_id": "lib2", "item_id": "item-ref"},
	}
	links, err = service.PlaybackLinks(ctx, refTask)
	if err != nil || len(links) != 1 {
		t.Fatalf("reference links %v err %v", links, err)
	}
	refLink := links[0].(*httpsrv.OrderedMap)
	if refLink.String("name") != "My Emby · Other" || !strings.Contains(refLink.String("url"), "id=item-ref") {
		t.Fatalf("reference link %v", jsonField(t, refLink))
	}
	for _, call := range fake.calls() {
		if call.Path == "/Items" {
			t.Fatalf("reference resolution called /Items: %+v", call)
		}
	}

	// Sessions.
	sessions, err := service.Sessions(ctx, task)
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("sessions %+v", sessions)
	}
	firstSession := sessions[0].(*httpsrv.OrderedMap)
	wantSessionKeys := "server_id,item_id,server_name,session_id,client,device_name,user_name,last_activity"
	if strings.Join(firstSession.Keys(), ",") != wantSessionKeys {
		t.Fatalf("session keys %v", firstSession.Keys())
	}
	if firstSession.String("server_id") != "srv1" || firstSession.String("item_id") != "item-1" ||
		firstSession.String("server_name") != "My Emby · Movies" || firstSession.String("session_id") != "s1" ||
		firstSession.String("client") != "Web" || firstSession.String("device_name") != "TV" ||
		firstSession.String("user_name") != "u" || firstSession.String("last_activity") != "2026-01-01T00:00:00Z" {
		t.Fatalf("first session %v", jsonField(t, firstSession))
	}
	secondSession := sessions[1].(*httpsrv.OrderedMap)
	if secondSession.String("session_id") != "s5" || secondSession.String("client") != "" || secondSession.String("device_name") != "Phone" {
		t.Fatalf("second session %v", jsonField(t, secondSession))
	}
	var sessionsCall *mediaRequest
	for index := range fake.calls() {
		call := fake.calls()[index]
		if call.Path == "/Sessions" {
			sessionsCall = &call
		}
	}
	if sessionsCall == nil || sessionsCall.RawQuery != "activeWithinSeconds=900" {
		t.Fatalf("sessions call %+v", sessionsCall)
	}

	// Seek success.
	if err := service.Seek(ctx, task, "srv1", "s1", 123); err != nil {
		t.Fatalf("seek: %v", err)
	}
	var playCall *mediaRequest
	for index := range fake.calls() {
		call := fake.calls()[index]
		if call.Method == "POST" && strings.HasSuffix(call.Path, "/Playing") {
			playCall = &call
		}
	}
	wantPlayQuery := "playCommand=PlayNow&itemIds=item-1&startPositionTicks=1230000000"
	if playCall == nil || playCall.Path != "/Sessions/s1/Playing" || playCall.RawQuery != wantPlayQuery {
		t.Fatalf("play call %+v", playCall)
	}

	// Seek errors.
	if err := service.Seek(ctx, task, "srv1", "nope", 10); err == nil || err.Error() != "播放器会话不存在、已离线或无远程控制权限" {
		t.Fatalf("seek missing session %v", err)
	}
	if err := service.Seek(ctx, task, "srv1", "s1", -1); err == nil || err.Error() != "播放时间超出允许范围" {
		t.Fatalf("seek negative %v", err)
	}
	if err := service.Seek(ctx, task, "srv1", "s1", 7*24*3600+1); err == nil || err.Error() != "播放时间超出允许范围" {
		t.Fatalf("seek too large %v", err)
	}
	if err := service.Seek(ctx, task, "missing-server", "s1", 10); err == nil || err.Error() != "媒体库影片匹配不唯一" {
		t.Fatalf("seek server mismatch %v", err)
	}

	// Multiple matched entries for the same server -> ambiguous.
	multiTask := map[string]any{
		"progress": map[string]any{
			"output":   map[string]any{"save_dir": "/media/movies/Film"},
			"metadata": map[string]any{"dvdid": "ABC-123"},
		},
		"file_organizer": map[string]any{"organized_files": []any{"/other/Film2/file.mkv"}},
	}
	links, err = service.PlaybackLinks(ctx, multiTask)
	if err != nil || len(links) != 2 {
		t.Fatalf("multi links %v err %v", links, err)
	}
	if err := service.Seek(ctx, multiTask, "srv1", "s1", 10); err == nil || err.Error() != "媒体库影片匹配不唯一" {
		t.Fatalf("seek ambiguous %v", err)
	}

	// /Sessions failure propagates.
	fake.json("GET /Sessions", 500, `{}`)
	err = service.Seek(ctx, task, "srv1", "s1", 5)
	if err == nil || ConnectionError(err) != "HTTP 500：请检查服务地址与权限" {
		t.Fatalf("seek sessions error %v", err)
	}

	// Session id quoting.
	if got := pythonQuote("s 1/2+x"); got != "s%201%2F2%2Bx" {
		t.Fatalf("quote %q", got)
	}
	// Token search boundaries.
	if !tokenSearch("abc-123 title", "ABC-123") {
		t.Fatal("token should match")
	}
	if tokenSearch("xabc-123", "ABC-123") {
		t.Fatal("token should not match inside a word")
	}
	if !tokenSearch("ppv 1234", "PPV-1234") {
		t.Fatal("optional separator should match")
	}
	if tokenSearch("ppv 1234", "PPV-123") {
		t.Fatal("trailing digit must reject the token match")
	}
}

func TestMediaArtworkAdapter(t *testing.T) {
	fake := newFakeMedia(t)
	fake.json("GET /Library/VirtualFolders", 200, `{"Items":[{"ItemId":"lib1","Name":"Movies","Locations":["/media/lib1"]}]}`)
	fake.set("GET /Items", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"Items":[{"Id":"101","Name":"Movie Title","Path":"/media/lib1/Movie/movie.mp4"}],"TotalRecordCount":1}`)
	})
	fake.set("GET /Items/101/Images/Primary/0", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = io.WriteString(w, "cover-bytes")
	})
	fake.set("GET /Items/101/Images/Backdrop/0", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = io.WriteString(w, "fan-bytes")
	})
	fake.set("POST /Items/101/Images/Primary/0", func(w http.ResponseWriter, r *http.Request) {})
	fake.set("DELETE /Items/101/Images/Primary/0", func(w http.ResponseWriter, r *http.Request) {})

	clock := newClockBox()
	service := New(Deps{DataDir: t.TempDir(), IsDocker: testZeroBool(), Now: clock.now})
	saveTestServers(t, service, Server{ID: "srv1", Name: "Emby", Type: "emby", URL: fake.URL(), APIKey: "k", Libraries: []string{"lib1"}})
	movies, errorsList := service.MediaCatalog()
	if len(errorsList) != 0 || len(movies) != 1 {
		t.Fatalf("catalog %v %v", errorsList, movies)
	}
	taskID := movies[0].String("id")

	// Cover thumbnail.
	content, mediaType, err := service.Image(context.Background(), taskID, "cover", 0, true)
	if err != nil || string(content) != "cover-bytes" || mediaType != "image/jpeg" {
		t.Fatalf("cover image %q %q %v", content, mediaType, err)
	}
	var coverCall *mediaRequest
	for index := range fake.calls() {
		call := fake.calls()[index]
		if call.Path == "/Items/101/Images/Primary/0" && call.Method == "GET" {
			coverCall = &call
		}
	}
	if coverCall == nil || coverCall.RawQuery != "MaxWidth=360&MaxHeight=540" || coverCall.Header.Get("X-Emby-Token") != "k" {
		t.Fatalf("cover call %+v", coverCall)
	}

	// Fanart ignores thumbnail sizing (only MaxWidth=1200).
	content, mediaType, err = service.Image(context.Background(), taskID, "fanart", 0, true)
	if err != nil || string(content) != "fan-bytes" || mediaType != "image/png" {
		t.Fatalf("fanart image %q %q %v", content, mediaType, err)
	}
	var fanCall *mediaRequest
	for index := range fake.calls() {
		call := fake.calls()[index]
		if call.Path == "/Items/101/Images/Backdrop/0" && call.Method == "GET" {
			fanCall = &call
		}
	}
	if fanCall == nil || fanCall.RawQuery != "MaxWidth=1200" {
		t.Fatalf("fanart call %+v", fanCall)
	}

	// WriteImage posts image/jpeg and clears the catalog cache.
	revBefore := service.MediaRevision()
	if err := service.WriteImage(context.Background(), taskID, "cover", 0, []byte("jpegdata")); err != nil {
		t.Fatalf("write image: %v", err)
	}
	var writeCall *mediaRequest
	for index := range fake.calls() {
		call := fake.calls()[index]
		if call.Method == "POST" && call.Path == "/Items/101/Images/Primary/0" {
			writeCall = &call
		}
	}
	if writeCall == nil || string(writeCall.Body) != "jpegdata" || writeCall.ContentType != "image/jpeg" || writeCall.RawQuery != "" {
		t.Fatalf("write call %+v", writeCall)
	}
	if service.MediaRevision() == revBefore {
		t.Fatal("write did not clear catalog cache")
	}

	// DeleteImage performs DELETE /Items/{id}/Images/Primary/{index}.
	revBefore = service.MediaRevision()
	if err := service.DeleteImage(context.Background(), taskID, "cover", 0); err != nil {
		t.Fatalf("delete image: %v", err)
	}
	var deleteCall *mediaRequest
	for index := range fake.calls() {
		call := fake.calls()[index]
		if call.Method == "DELETE" && call.Path == "/Items/101/Images/Primary/0" {
			deleteCall = &call
		}
	}
	if deleteCall == nil || deleteCall.RawQuery != "" {
		t.Fatalf("delete call %+v", deleteCall)
	}
	if service.MediaRevision() == revBefore {
		t.Fatal("delete did not clear catalog cache")
	}

	// Upstream image error propagates.
	fake.json("GET /Items/101/Images/Primary/0", 500, `{}`)
	if _, _, err := service.Image(context.Background(), taskID, "cover", 0, false); err == nil || ConnectionError(err) != "HTTP 500：请检查服务地址与权限" {
		t.Fatalf("image error %v", err)
	}

	// Unknown media task id.
	if _, _, err := service.Image(context.Background(), "media-unknown", "cover", 0, false); err == nil || err.Error() != "媒体库影片不存在或已取消绑定" {
		t.Fatalf("unknown task err %v", err)
	}
}

func TestIdentifierAndFC2Helpers(t *testing.T) {
	cases := []struct {
		text string
		want string
		ok   bool
	}{
		{"movie.mp4 ABP-123 Title ABP-123", "ABP-123", true},
		{"FC2-PPV-7654321 movie No Provider", "PPV-7654321", true},
		{"no identifier here", "", false},
		{"ABC123456789", "", false},
		{"xABC-123", "XABC-123", true},
		{"9ABC-123", "", false},
	}
	for _, tc := range cases {
		got, ok := matchMovieIdentifier(tc.text)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("matchMovieIdentifier(%q) = %q,%v want %q,%v", tc.text, got, ok, tc.want, tc.ok)
		}
	}
	if match := fc2Re.FindStringSubmatch("FC2 PPV 1234567"); match == nil || match[1] != "1234567" {
		t.Fatalf("fc2 match %v", match)
	}
	if match := fc2Re.FindStringSubmatch("FC2-PPV-7654321"); match == nil || match[1] != "7654321" {
		t.Fatalf("fc2 match 2 %v", match)
	}
}
