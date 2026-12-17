package browser

import (
	"bufio"
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

func TestLocalLeaseMutualExclusion(t *testing.T) {
	l := NewLocalLease()
	ctx := context.Background()
	if err := l.Acquire(ctx); err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := l.Acquire(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second acquire = %v, want deadline", err)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	if err := l.Acquire(ctx); err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	_ = l.Release()
}

// pipeServer answers one control-socket conversation on the server end.
func pipeServer(t *testing.T, conn net.Conn, reply string, expectRelease bool) {
	t.Helper()
	go func() {
		reader := bufio.NewReader(conn)
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		if !strings.HasPrefix(line, "browser-acquire ") {
			t.Errorf("unexpected command %q", line)
		}
		_, _ = conn.Write([]byte(reply + "\n"))
		if expectRelease && reply == "ok" {
			line, err = reader.ReadString('\n')
			if err == nil && strings.TrimSpace(line) != "browser-release" {
				t.Errorf("unexpected release command %q", line)
			}
			_, _ = conn.Write([]byte("ok\n"))
		}
		_ = conn.Close()
	}()
}

func TestXDesktopLeaseAcquireRelease(t *testing.T) {
	client, server := net.Pipe()
	pipeServer(t, server, "ok", true)
	l := &XDesktopLease{Dial: func(ctx context.Context) (net.Conn, error) { return client, nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := l.Acquire(ctx); err != nil {
		t.Fatalf("acquire: %v", err)
	}
	// Re-acquire on the same lease object is a no-op (already held).
	if err := l.Acquire(ctx); err != nil {
		t.Fatalf("re-acquire: %v", err)
	}
	if err := l.Release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	// Release is idempotent.
	if err := l.Release(); err != nil {
		t.Fatalf("second release: %v", err)
	}
}

func TestXDesktopLeaseUnsupportedSupervisor(t *testing.T) {
	client, server := net.Pipe()
	pipeServer(t, server, "error unknown command", false)
	l := &XDesktopLease{Dial: func(ctx context.Context) (net.Conn, error) { return client, nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := l.Acquire(ctx); !errors.Is(err, ErrLeaseUnsupported) {
		t.Fatalf("old supervisor = %v, want ErrLeaseUnsupported", err)
	}
}

func TestXDesktopLeaseBusy(t *testing.T) {
	client, server := net.Pipe()
	pipeServer(t, server, "error desktop busy", false)
	l := &XDesktopLease{Dial: func(ctx context.Context) (net.Conn, error) { return client, nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := l.Acquire(ctx)
	if err == nil || err.Error() != "desktop busy" {
		t.Fatalf("busy = %v", err)
	}
}

func TestXDesktopLeaseDialFailure(t *testing.T) {
	l := &XDesktopLease{Dial: func(ctx context.Context) (net.Conn, error) {
		return nil, errors.New("no socket")
	}}
	if err := l.Acquire(context.Background()); err == nil {
		t.Fatal("dial failure must propagate")
	}
}

func TestDefaultDesktopLeaseSelection(t *testing.T) {
	t.Setenv("JAVSP_XDESKTOP_CONTROL", "")
	if _, ok := DefaultDesktopLease().(*LocalLease); !ok {
		// A real supervisor socket may exist on this host; only assert the
		// env-driven branch deterministically.
		t.Log("default lease is socket-backed on this host")
	}
	t.Setenv("JAVSP_XDESKTOP_CONTROL", "/tmp/javsp-test-control.sock")
	if _, ok := DefaultDesktopLease().(*XDesktopLease); !ok {
		t.Fatal("configured control socket must select the cross-process lease")
	}
}

func TestEngineFromEnv(t *testing.T) {
	t.Setenv("JAVSP_BROWSER_ENGINE", "")
	if EngineFromEnv() != "python" || GoEngineEnabled() {
		t.Fatal("default engine must stay python")
	}
	t.Setenv("JAVSP_BROWSER_ENGINE", "go")
	if EngineFromEnv() != "go" || !GoEngineEnabled() {
		t.Fatal("go engine not selected")
	}
	t.Setenv("JAVSP_BROWSER_ENGINE", " GO ")
	if EngineFromEnv() != "go" {
		t.Fatal("engine value must be trimmed/case-folded")
	}
	t.Setenv("JAVSP_BROWSER_ENGINE", "python")
	if EngineFromEnv() != "python" {
		t.Fatal("explicit python fallback")
	}
	t.Setenv("JAVSP_BROWSER_ENGINE", "anything-else")
	if EngineFromEnv() != "python" {
		t.Fatal("unknown values must fall back to python")
	}
}