package sidecar

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestOriginAllowed(t *testing.T) {
	cases := []struct {
		origin string
		host   string
		want   bool
	}{
		{"", "example.com", true},
		{"http://example.com", "example.com", true},
		{"http://example.com:8090", "example.com:8090", true},
		{"https://example.com", "example.com:443", true},
		{"https://example.com", "example.com", true},
		{"http://example.com:443", "example.com", false},
		{"https://evil.com", "example.com", false},
		{"http://example.com.evil.com", "example.com", false},
		{"http://user:pass@example.com", "example.com", false},
		{"javascript:alert(1)", "example.com", false},
		{"http://example.com", "", false},
	}
	for _, tc := range cases {
		if got := OriginAllowed(tc.origin, tc.host); got != tc.want {
			t.Errorf("OriginAllowed(%q, %q) = %v, want %v", tc.origin, tc.host, got, tc.want)
		}
	}
}

func buildMaskedFrame(opcode byte, payload []byte, fin bool) []byte {
	mask := []byte{1, 2, 3, 4}
	var header []byte
	first := opcode
	if fin {
		first |= 0x80
	}
	header = append(header, first)
	switch {
	case len(payload) < 126:
		header = append(header, 0x80|byte(len(payload)))
	case len(payload) <= 0xFFFF:
		header = append(header, 0x80|126)
		ext := make([]byte, 2)
		binary.BigEndian.PutUint16(ext, uint16(len(payload)))
		header = append(header, ext...)
	default:
		header = append(header, 0x80|127)
		ext := make([]byte, 8)
		binary.BigEndian.PutUint64(ext, uint64(len(payload)))
		header = append(header, ext...)
	}
	header = append(header, mask...)
	masked := make([]byte, len(payload))
	for i := range payload {
		masked[i] = payload[i] ^ mask[i%4]
	}
	return append(header, masked...)
}

func TestWebSocketFrameReadWrite(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	ws := &wsConn{conn: server, br: bufio.NewReader(server)}

	go func() {
		_, _ = client.Write(buildMaskedFrame(wsOpText, []byte("hello"), true))
		_, _ = client.Write(buildMaskedFrame(wsOpBinary, []byte("part1-"), false))
		_, _ = client.Write(buildMaskedFrame(wsOpContinuation, []byte("part2"), true))
		big := bytes.Repeat([]byte("x"), 200)
		_, _ = client.Write(buildMaskedFrame(wsOpBinary, big, true))
		_, _ = client.Write(buildMaskedFrame(wsOpPing, []byte("p"), true))
	}()
	op, payload, err := ws.ReadMessage()
	if err != nil || op != wsOpText || string(payload) != "hello" {
		t.Fatalf("text frame = %d %q %v", op, payload, err)
	}
	op, payload, err = ws.ReadMessage()
	if err != nil || op != wsOpBinary || string(payload) != "part1-part2" {
		t.Fatalf("fragmented = %d %q %v", op, payload, err)
	}
	op, payload, err = ws.ReadMessage()
	if err != nil || op != wsOpBinary || len(payload) != 200 {
		t.Fatalf("extended frame = %d len=%d %v", op, len(payload), err)
	}
	op, payload, err = ws.ReadMessage()
	if err != nil || op != wsOpPing || string(payload) != "p" {
		t.Fatalf("ping = %d %q %v", op, payload, err)
	}

	// Server -> client frames are unmasked.
	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		_ = ws.SendBinary([]byte("out"))
		_ = ws.SendText([]byte("txt"))
	}()
	readServerFrame := func() (byte, []byte) {
		header := make([]byte, 2)
		if _, err := io.ReadFull(client, header); err != nil {
			t.Fatalf("read header: %v", err)
		}
		if header[1]&0x80 != 0 {
			t.Fatal("server frames must be unmasked")
		}
		length := int(header[1] & 0x7F)
		payload := make([]byte, length)
		_, _ = io.ReadFull(client, payload)
		return header[0] & 0x0F, payload
	}
	op, payload = readServerFrame()
	if op != wsOpBinary || string(payload) != "out" {
		t.Fatalf("server binary = %d %q", op, payload)
	}
	op, payload = readServerFrame()
	if op != wsOpText || string(payload) != "txt" {
		t.Fatalf("server text = %d %q", op, payload)
	}
	<-writeDone
}

func TestDesktopHubSingleViewer(t *testing.T) {
	hub := NewDesktopHub()
	v1 := hub.Claim("s1", nil)
	if hub.Superseded(v1) {
		t.Fatal("first viewer must be current")
	}
	v2 := hub.Claim("s2", nil)
	if !hub.Superseded(v1) || hub.Superseded(v2) {
		t.Fatal("second claim must supersede first")
	}
	select {
	case <-v1.done:
	case <-time.After(time.Second):
		t.Fatal("superseded viewer must be marked done")
	}
	hub.Release(v2)
	if !hub.Superseded(v2) {
		t.Fatal("released viewer is no longer current")
	}
	// Revoke with mismatched session is a no-op.
	v3 := hub.Claim("s3", nil)
	hub.Revoke("other")
	if hub.Superseded(v3) {
		t.Fatal("revoke for another session must not close current viewer")
	}
	hub.Revoke("s3")
	select {
	case <-v3.done:
	case <-time.After(time.Second):
		t.Fatal("revoke must close matching current viewer")
	}
}

// TestServeVNCWaitsForLateDesktop: the container entrypoint no longer gates
// Go on desktop readiness, so a viewer arriving while the supervisor / x11vnc
// is still starting waits briefly and connects instead of getting 502.
func TestServeVNCWaitsForLateDesktop(t *testing.T) {
	hub := NewDesktopHub()
	serverSide, clientSide := net.Pipe()
	defer clientSide.Close()
	defer serverSide.Close()
	var mu sync.Mutex
	attempts := 0
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ServeVNC(w, r, VNCProxyConfig{
			Hub: hub, Allowed: func() bool { return true }, SessionID: "sess-late",
			EnsureDesktop: func() bool { return false },
			DesktopWait:   2 * time.Second,
			DialVNC: func() (net.Conn, error) {
				mu.Lock()
				defer mu.Unlock()
				attempts++
				if attempts < 3 {
					return nil, errors.New("vnc not ready")
				}
				return serverSide, nil
			},
		})
	})
	server := httptest.NewServer(handler)
	defer server.Close()
	conn, response := dialWS(t, server.URL, "/api/manual-browser/sess-late/desktop", "dGhlIHNhbXBsZSBub25jZQ==", []string{"binary"})
	if response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("handshake status = %d, want 101 after late desktop", response.StatusCode)
	}
	mu.Lock()
	got := attempts
	mu.Unlock()
	if got < 3 {
		t.Fatalf("dial attempts = %d, want >= 3", got)
	}
	_ = conn
}

func TestServeVNCEndToEndProxy(t *testing.T) {
	hub := NewDesktopHub()
	vncServerSide, vncClientSide := net.Pipe()
	defer vncServerSide.Close()
	allowed := true
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ServeVNC(w, r, VNCProxyConfig{
			Hub: hub, Allowed: func() bool { return allowed }, SessionID: "sess-1",
			DialVNC:       func() (net.Conn, error) { return vncClientSide, nil },
			EnsureDesktop: func() bool { return true },
		})
	})
	server := httptest.NewServer(handler)
	defer server.Close()
	addr := strings.TrimPrefix(server.URL, "http://")
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	key := "dGhlIHNhbXBsZSBub25jZQ=="
	request := fmt.Sprintf("GET /ws HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", addr, key)
	if _, err := conn.Write([]byte(request)); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	statusLine, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("upgrade status = %q (%v)", statusLine, err)
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if line == "\r\n" {
			break
		}
	}
	// Client -> VNC forwarding.
	if _, err := conn.Write(buildMaskedFrame(wsOpBinary, []byte("ping-vnc"), true)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	n, err := vncServerSide.Read(buf)
	if err != nil || string(buf[:n]) != "ping-vnc" {
		t.Fatalf("vnc inbound = %q (%v)", buf[:n], err)
	}
	// VNC -> client forwarding.
	if _, err := vncServerSide.Write([]byte("screen-bytes")); err != nil {
		t.Fatal(err)
	}
	header := make([]byte, 2)
	if _, err := io.ReadFull(reader, header); err != nil {
		t.Fatal(err)
	}
	if header[0]&0x0F != wsOpBinary || header[1]&0x80 != 0 {
		t.Fatalf("unexpected server frame header %v", header)
	}
	payload := make([]byte, int(header[1]&0x7F))
	if _, err := io.ReadFull(reader, payload); err != nil {
		t.Fatal(err)
	}
	if string(payload) != "screen-bytes" {
		t.Fatalf("vnc outbound = %q", payload)
	}

	// Unauthorized viewer is refused before upgrade.
	allowed = false
	conn2, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.Close()
	_, _ = conn2.Write([]byte(request))
	resp, err := http.ReadResponse(bufio.NewReader(conn2), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unauthorized status = %d", resp.StatusCode)
	}
}

func TestEnsureDesktopSkipsRemoteVNC(t *testing.T) {
	t.Setenv("JAVSP_GOOGLE_VNC_HOST", "10.0.0.5")
	if DesktopManaged() {
		t.Fatal("remote VNC host must not be managed")
	}
	if EnsureDesktop(time.Second) {
		t.Fatal("remote VNC must not be started")
	}
	t.Setenv("JAVSP_GOOGLE_VNC_HOST", "127.0.0.1")
	if !DesktopManaged() {
		t.Fatal("loopback VNC host must be managed")
	}
}
