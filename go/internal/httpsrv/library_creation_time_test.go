package httpsrv

import (
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLibraryOverviewNanosecondsFiltersAndETag(t *testing.T) {
	root := t.TempDir()
	var items []*OrderedMap
	for _, id := range []string{"z", "a", "b"} {
		video := filepath.Join(root, id, id+".mp4")
		writeMediaSortVideo(t, video, time.Now())
		items = append(items, mediaSortFilm(id, video, "2021-01-01T00:00:00Z", "2020-01-01T00:00:00Z", "Film "+id, "Alice"))
	}
	srv, _ := newMediaSortServer(t, items, t.TempDir())
	var extra atomic.Int64
	extra.Store(1)
	r := srv.lib.mediaResolver()
	r.SetStatFunc(func(p string) (int64, bool) {
		ns := int64(1790000000000000000)
		if filepath.Base(p) == "z.mp4" {
			ns += extra.Load()
		}
		return ns, true
	})
	opts := OverviewOptions{Sort: "added_at", Direction: "desc", Query: "Film", GroupBy: "actress", Group: "Alice"}
	if got := strings.Join(collectLibraryPages(t, srv, opts, 1), ","); got != "z,a,b" {
		t.Fatal(got)
	}
	old, _ := srv.lib.OverviewPageJSON(2, 0, nil, opts)
	extra.Store(-1)
	r.Invalidate()
	now, _ := srv.lib.OverviewPageJSON(2, 0, nil, opts)
	if old == now || strings.Join(collectLibraryPages(t, srv, opts, 1), ",") != "a,b,z" {
		t.Fatal(old, now)
	}
	opts.Direction = "asc"
	if got := strings.Join(collectLibraryPages(t, srv, opts, 2), ","); got != "z,a,b" {
		t.Fatal(got)
	}
}
func TestLibraryOverviewAddedAtPublicationAndUpdatedSortsNotChanged(t *testing.T) {
	var items []*OrderedMap
	root := t.TempDir()
	for i, id := range []string{"f1", "f2", "f3"} {
		video := filepath.Join(root, id, id+".mp4")
		writeMediaSortVideo(t, video, time.Date(2020+i, 1, 1, 0, 0, 0, 0, time.UTC))
		item := mediaSortFilm(id, video, "2026-01-0"+strconv.Itoa(3-i)+"T10:00:00", "2026-01-0"+strconv.Itoa(3-i)+"T10:00:00", "title", "Alice")
		item.Set("updated_at", "2026-01-0"+strconv.Itoa(i+1)+"T10:00:00")
		item.Map("progress").Map("metadata").Set("publish_date", "202"+strconv.Itoa(5-i)+"-01-01")
		items = append(items, item)
	}
	srv, _ := newMediaSortServer(t, items, t.TempDir())
	for _, opts := range []OverviewOptions{{Sort: "publish_date", Direction: "desc"}, {Sort: "updated_at", Direction: "asc"}} {
		if got := strings.Join(collectLibraryPages(t, srv, opts, 2), ","); got != "f1,f2,f3" {
			t.Fatal(opts, got)
		}
	}
}
