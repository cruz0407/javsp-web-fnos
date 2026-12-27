package httpsrv

import (
	"bytes"
	"container/list"
	"context"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	_ "golang.org/x/image/webp"
)

const avatarMaxBytes = 8 << 20

var safeAvatarID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

type avatarJob struct {
	id     string
	done   chan struct{}
	queued *list.Element
}

type avatarCache struct {
	ctx     context.Context
	client  http.Client
	mu      sync.Mutex
	queue   list.List
	jobs    map[string]*avatarJob
	retry   map[string]time.Time
	workers int
	work    sync.WaitGroup
}

func (c *avatarCache) init(d Deps) {
	c.ctx = d.AvatarContext
	if c.ctx == nil {
		c.ctx = context.Background()
	}
	c.jobs = make(map[string]*avatarJob)
	c.retry = make(map[string]time.Time)
	transport := d.AvatarTransport
	if transport == nil && d.AvatarProxy != nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.Proxy = func(r *http.Request) (*url.URL, error) {
			raw := d.AvatarProxy()
			if raw == "" {
				return http.ProxyFromEnvironment(r)
			}
			p, err := url.Parse(raw)
			if err != nil || p.Host == "" {
				return nil, errors.New("invalid avatar proxy")
			}
			return p, nil
		}
		transport = tr
	}
	c.client = http.Client{Timeout: 4 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (s *Server) avatarPath(id string) string {
	return filepath.Join(s.DataDir(), "avatar-cache", id+".img")
}

func (s *Server) openAvatar(id string) (*os.File, os.FileInfo) {
	for _, path := range []string{filepath.Join(s.WebDir(), "assets", "avatars", id+".webp"), s.avatarPath(id)} {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			continue
		}
		f, err := os.Open(path)
		if err == nil {
			return f, info
		}
	}
	return nil, nil
}

func (s *Server) serveAvatar(w http.ResponseWriter, r *http.Request, id string) bool {
	f, info := s.openAvatar(id)
	if f == nil {
		return false
	}
	defer f.Close()
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("ETag", fileETag(info))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// No filename extension: sniff the actual format, not the cache suffix.
	http.ServeContent(w, r, "", info.ModTime(), f)
	return true
}

// One job per catalog ID. A visible card promotes an already queued prefetch.
func (s *Server) queueAvatar(id string, visible bool) <-chan struct{} {
	c := &s.avatarCache
	if s.Deps.DisableAvatarDownloads || c.ctx == nil || c.ctx.Err() != nil || !safeAvatarID.MatchString(id) || s.avatarMap()[id].URL == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().Before(c.retry[id]) {
		return nil
	}
	if job := c.jobs[id]; job != nil {
		if visible && job.queued != nil {
			c.queue.MoveToFront(job.queued)
		}
		return job.done
	}
	job := &avatarJob{id: id, done: make(chan struct{})}
	c.jobs[id] = job
	if visible {
		job.queued = c.queue.PushFront(job)
	} else {
		job.queued = c.queue.PushBack(job)
	}
	if c.workers < 4 {
		c.workers++
		c.work.Add(1)
		go s.avatarWorker()
	}
	return job.done
}

func (s *Server) avatarWorker() {
	c := &s.avatarCache
	defer c.work.Done()
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.queue.Len() > 0 {
		job := c.queue.Remove(c.queue.Front()).(*avatarJob)
		job.queued = nil
		c.mu.Unlock()
		ok := c.ctx.Err() == nil && s.fillAvatar(job.id)
		c.mu.Lock()
		delete(c.jobs, job.id)
		if !ok {
			c.retry[job.id] = time.Now().Add(10 * time.Minute)
		} else {
			delete(c.retry, job.id)
		}
		close(job.done)
	}
	c.workers--
}

func (s *Server) fillAvatar(id string) bool {
	if f, _ := s.openAvatar(id); f != nil {
		f.Close()
		return true
	}
	c := &s.avatarCache
	req, err := http.NewRequestWithContext(c.ctx, http.MethodGet, s.avatarMap()[id].URL, nil)
	if err != nil || req.URL.Scheme != "https" || req.URL.Host != "raw.githubusercontent.com" || req.URL.User != nil {
		return false
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/122.0 Safari/537.36")
	resp, err := c.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength > avatarMaxBytes {
		return false
	}
	typ, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, avatarMaxBytes+1))
	if err != nil || len(data) > avatarMaxBytes || !validAvatar(data, typ) {
		return false
	}
	path := s.avatarPath(id)
	dir := filepath.Dir(path)
	if os.MkdirAll(dir, 0700) != nil {
		return false
	}
	f, err := os.CreateTemp(dir, ".avatar-*")
	if err != nil {
		return false
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if f.Close() != nil || err != nil {
		return false
	}
	return os.Rename(f.Name(), path) == nil
}

func validAvatar(data []byte, typ string) bool {
	switch typ {
	case "image/jpeg", "image/png", "image/webp":
	default:
		return false
	}
	if http.DetectContentType(data) != typ {
		return false
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 4096 || cfg.Height > 4096 || cfg.Width*cfg.Height > 4<<20 {
		return false
	}
	_, _, err = image.Decode(bytes.NewReader(data))
	return err == nil
}
