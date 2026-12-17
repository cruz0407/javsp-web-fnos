package browser

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

// DesktopLease is the single-desktop mutual exclusion seam. Python keeps the
// Google-image browser and the manual browser apart with an in-process lock;
// once the Go engine owns manual sessions in a different process than the
// Python Google browser, the lease must cross processes (study §4.7).
//
// Acquire must be interruptible: the Manager retries with short timeouts and
// re-checks cancel/deadline between attempts (desktop.acquire(timeout=.1)
// parity). Release is idempotent.
type DesktopLease interface {
	Acquire(ctx context.Context) error
	Release() error
}

// ErrLeaseUnsupported is returned by XDesktopLease when the running desktop
// supervisor predates the browser-acquire/browser-release commands. The Go
// engine must not silently share :99 with the Python Google browser in that
// case; the caller decides (fail or explicitly configured local fallback).
var ErrLeaseUnsupported = errors.New("desktop supervisor does not support browser leases")

// LocalLease is the in-process single-owner lease (tests, or single-process
// deployments where no other process touches the desktop).
type LocalLease struct {
	ch chan struct{}
}

func NewLocalLease() *LocalLease { return &LocalLease{ch: make(chan struct{}, 1)} }

func (l *LocalLease) Acquire(ctx context.Context) error {
	select {
	case l.ch <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *LocalLease) Release() error {
	select {
	case <-l.ch:
	default:
	}
	return nil
}

// XDesktopLease speaks the desktop supervisor control socket
// (JAVSP_XDESKTOP_CONTROL, default /tmp/javsp-xdesktop.sock). Protocol:
//
//	browser-acquire <owner>\n -> "ok\n" (lease held) | "error <reason>\n"
//	browser-release\n         -> "ok\n"
//
// The lease is bound to the connection: the supervisor releases it when the
// connection drops, so a crashed Go process can never keep the desktop. The
// supervisor-side commands are the P3b-linux integration point; this client
// fails loudly (ErrLeaseUnsupported) against an old supervisor instead of
// pretending to hold a cross-process lease.
type XDesktopLease struct {
	Path string
	// Dial is injectable for tests (net.Pipe); defaults to unix dial.
	Dial func(ctx context.Context) (net.Conn, error)

	mu    sync.Mutex
	conn  net.Conn
	owner string
}

func NewXDesktopLease(path string) *XDesktopLease { return &XDesktopLease{Path: path} }

func (l *XDesktopLease) dial(ctx context.Context) (net.Conn, error) {
	if l.Dial != nil {
		return l.Dial(ctx)
	}
	path := l.Path
	if path == "" {
		path = XDesktopControlPath()
	}
	var d net.Dialer
	return d.DialContext(ctx, "unix", path)
}

func (l *XDesktopLease) Acquire(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn != nil {
		return nil // already held by this lease object
	}
	conn, err := l.dial(ctx)
	if err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	}
	owner := randomToken(12)
	if _, err := conn.Write([]byte("browser-acquire " + owner + "\n")); err != nil {
		_ = conn.Close()
		return err
	}
	reply, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		_ = conn.Close()
		return err
	}
	reply = strings.TrimSpace(reply)
	switch {
	case reply == "ok":
		l.conn = conn
		l.owner = owner
		return nil
	case strings.Contains(reply, "unknown command"):
		_ = conn.Close()
		return ErrLeaseUnsupported
	default:
		_ = conn.Close()
		if strings.HasPrefix(reply, "error ") {
			return errors.New(strings.TrimPrefix(reply, "error "))
		}
		return errors.New("desktop lease refused")
	}
}

func (l *XDesktopLease) Release() error {
	l.mu.Lock()
	conn := l.conn
	l.conn = nil
	l.owner = ""
	l.mu.Unlock()
	if conn == nil {
		return nil
	}
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = conn.Write([]byte("browser-release\n"))
	_ = conn.Close()
	return nil
}

// XDesktopControlPath mirrors the supervisor control socket location.
func XDesktopControlPath() string {
	if path := os.Getenv("JAVSP_XDESKTOP_CONTROL"); path != "" {
		return path
	}
	return "/tmp/javsp-xdesktop.sock"
}

// DefaultDesktopLease picks the cross-process lease when a control socket is
// configured or present, else the in-process lease. Windows dev hosts have no
// supervisor socket, so tests/local runs stay in-process.
func DefaultDesktopLease() DesktopLease {
	path := XDesktopControlPath()
	if os.Getenv("JAVSP_XDESKTOP_CONTROL") != "" {
		return NewXDesktopLease(path)
	}
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		return NewXDesktopLease(path)
	}
	return NewLocalLease()
}