package httpsrv

import "javsp-go/internal/mediatime"

func (l *LibraryService) mediaResolver() *mediatime.Resolver {
	if s, ok := l.sources.(interface{ MediaTimes() *mediatime.Resolver }); ok {
		return s.MediaTimes()
	}
	l.mediaMu.Lock()
	defer l.mediaMu.Unlock()
	if l.mediaTimes == nil {
		dir := ""
		if l.srv != nil {
			dir = l.srv.Deps.DataDir
		}
		l.mediaTimes = mediatime.NewResolver(dir)
	}
	return l.mediaTimes
}
func libraryMediaQuery(item *OrderedMap) mediatime.Query {
	organized, ok := item.Get("_media_organized")
	if !ok {
		organized = mustGet(item, "_video_paths")
	}
	var dir string
	if p := item.Map("progress"); p != nil {
		if out := p.Map("output"); out != nil {
			dir = out.String("save_dir")
		}
	}
	return mediatime.Candidates(stringList(organized), stringList(mustGet(item, "_media_inputs")), dir, item.String("file_name"), item.String("input_directory"))
}
