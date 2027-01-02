package mediatime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"
)

type identity struct {
	Volume             string
	Ino                uint64
	Birth, Size, Mtime int64
	SHA                string
	Dev, Links         uint64 `json:"-"`
}

func (i identity) strong() bool { return i.Volume != "" && i.Ino != 0 && i.Birth > 0 }
func (i identity) encode() string {
	if i.strong() {
		i.Size = 0
		i.Mtime = 0
		i.SHA = ""
	}
	b, _ := json.Marshal(i)
	return "2:" + string(b)
}
func decode(s string) (id identity) {
	if len(s) > 2 && s[:2] == "2:" {
		_ = json.Unmarshal([]byte(s[2:]), &id)
	}
	return
}
func (i identity) matches(s string) bool {
	if i.strong() {
		return s == i.encode()
	}
	other := decode(s)
	return i.SHA != "" && i.SHA == other.SHA && i.Size == other.Size && i.Ino == other.Ino && i.Volume == other.Volume && i.Birth == other.Birth
}
func (i identity) stamp() (int64, string) {
	if i.Birth > 0 {
		return i.Birth, "birth"
	}
	if i.Mtime > 0 {
		return i.Mtime, "mtime_snapshot"
	}
	return 0, "unknown"
}
func inspect(p string, stat StatFunc) (identity, error) {
	f, e := openTrusted(p)
	if e != nil {
		return identity{}, e
	}
	defer f.Close()
	return inspectHandle(f, p, stat)
}
func inspectHandle(f *os.File, p string, stat StatFunc) (identity, error) {
	fi, e := f.Stat()
	if e != nil {
		return identity{}, e
	}
	if !fi.Mode().IsRegular() {
		return identity{}, os.ErrInvalid
	}
	id, e := platform(f)
	if e != nil {
		return identity{}, e
	}
	id.Size = fi.Size()
	id.Mtime = fi.ModTime().UnixNano()
	if id.Mtime <= 0 || !time.Unix(0, id.Mtime).Equal(fi.ModTime()) {
		id.Mtime = 0
	}
	if stat != nil {
		if ns, ok := stat(p); ok && ns > 0 {
			id.Birth = ns
		} else {
			id.Birth = 0
		}
	}
	return id, nil
}

// One bounded background reader per resolver. Never run this on a list request.
func digest(ctx context.Context, p string, id identity) (string, error) {
	return digestWithStat(ctx, p, id, nil)
}
func digestWithStat(ctx context.Context, p string, id identity, stat StatFunc) (string, error) {
	f, e := openTrusted(p)
	if e != nil {
		return "", e
	}
	defer f.Close()
	actual, e := inspectHandle(f, p, stat)
	if e != nil || actual != id {
		return "", os.ErrInvalid
	}
	h := sha256.New()
	buf := make([]byte, 1<<20)
	var total int64
	for {
		n, e := f.Read(buf)
		h.Write(buf[:n])
		total += int64(n)
		if e == io.EOF {
			break
		}
		if e != nil {
			return "", e
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Duration(n) * time.Second / (64 << 20)):
		}
	}
	now, e := inspectHandle(f, p, stat)
	if e != nil || now != id || total != id.Size {
		return "", os.ErrInvalid
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}
