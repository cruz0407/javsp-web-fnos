package sidecar

import (
	"bufio"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// shortTempSocket returns a unix-socket path short enough for sockaddr_un
// (108 bytes) on every platform; t.TempDir() names can exceed it on Windows.
func shortTempSocket(t *testing.T, prefix string) string {
	t.Helper()
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(os.TempDir(), prefix+hex.EncodeToString(suffix[:])+".sock")
	t.Cleanup(func() { _ = os.Remove(path) })
	return path
}

// fakeDesktopOwner is a stand-in for `python -m javsp_web.browser_manager
// --desktop-supervisor`: it answers the frozen control protocol (vnc-start /
// status) on a real unix socket and records every command it receives.
type fakeDesktopOwner struct {
	t        *testing.T
	path     string
	listener net.Listener
	mu       sync.Mutex
	commands []string
	vncReady bool // reply "ok" only once the fake x11vnc is listening
}

func startFakeDesktopOwner(t *testing.T, path string) *fakeDesktopOwner {
	t.Helper()
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Skipf("unix sockets unavailable on this platform: %v", err)
	}
	owner := &fakeDesktopOwner{t: t, path: path, listener: listener, vncReady: true}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go owner.answer(conn)
		}
	}()
	return owner
}

func (o *fakeDesktopOwner) answer(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	if err != nil {
		return
	}
	command := strings.TrimSpace(string(buf[:n]))
	o.mu.Lock()
	o.commands = append(o.commands, command)
	ready := o.vncReady
	o.mu.Unlock()
	reply := "error unknown command"
	switch command {
	case "vnc-start":
		if ready {
			reply = "ok"
		} else {
			reply = "error x11vnc 启动失败，远程桌面暂不可用"
		}
	case "status":
		reply = `{"display": ":99", "display_running": true, "vnc_port": 5900, "vnc_started": true}`
	}
	_, _ = conn.Write([]byte(reply + "\n"))
}

func (o *fakeDesktopOwner) saw(command string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, seen := range o.commands {
		if seen == command {
			return true
		}
	}
	return false
}

// fakeVNCServer is a stand-in for x11vnc: it sends the RFB protocol-version
// banner and then echoes every byte the viewer sends, so both forwarding
// directions are observable without a real X server.
type fakeVNCServer struct {
	listener net.Listener
	addr     string
}

func startFakeVNCServer(t *testing.T) *fakeVNCServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &fakeVNCServer{listener: listener, addr: listener.Addr().String()}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = conn.Write([]byte("RFB 003.008\n"))
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	return server
}

func (s *fakeVNCServer) port() string {
	_, port, err := net.SplitHostPort(s.addr)
	if err != nil {
		panic(err)
	}
	return port
}

// wsTestClient performs a raw RFC 6455 client handshake against the test
// server and reads/writes frames, so the assertions see exactly the bytes a
// noVNC browser client would see.
type wsTestClient struct {
	t      *testing.T
	conn   net.Conn
	reader *bufio.Reader
}

func dialWS(t *testing.T, serverURL, path, key string, protocols []string) (*wsTestClient, *http.Response) {
	t.Helper()
	addr := strings.TrimPrefix(serverURL, "http://")
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	request := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n", path, addr, key)
	if len(protocols) > 0 {
		request += "Sec-WebSocket-Protocol: " + strings.Join(protocols, ", ") + "\r\n"
	}
	request += "\r\n"
	if _, err := conn.Write([]byte(request)); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &wsTestClient{t: t, conn: conn, reader: reader}, response
}

func (c *wsTestClient) readFrame() (opcode byte, payload []byte) {
	c.t.Helper()
	var header [2]byte
	if _, err := io.ReadFull(c.reader, header[:]); err != nil {
		c.t.Fatalf("read frame header: %v", err)
	}
	if header[1]&0x80 != 0 {
		c.t.Fatal("server frames must be unmasked")
	}
	length := int64(header[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.reader, ext[:]); err != nil {
			c.t.Fatal(err)
		}
		length = int64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.reader, ext[:]); err != nil {
			c.t.Fatal(err)
		}
		length = int64(binary.BigEndian.Uint64(ext[:]))
	}
	payload = make([]byte, length)
	if _, err := io.ReadFull(c.reader, payload); err != nil {
		c.t.Fatalf("read frame payload: %v", err)
	}
	return header[0] & 0x0F, payload
}

func (c *wsTestClient) sendBinary(payload []byte) {
	c.t.Helper()
	if _, err := c.conn.Write(buildMaskedFrame(wsOpBinary, payload, true)); err != nil {
		c.t.Fatal(err)
	}
}

// TestServeVNCEndToEndDesktopOwner drives the full noVNC path with the real
// EnsureDesktop (unix control socket) and DefaultVNCDial (TCP) code paths:
// binary-subprotocol handshake, vnc-start to the desktop owner, RFB frame
// forwarding in both directions, and continuous revoke.
func TestServeVNCEndToEndDesktopOwner(t *testing.T) {
	controlPath := shortTempSocket(t, "javsp-vnc-e2e-")
	owner := startFakeDesktopOwner(t, controlPath)
	vnc := startFakeVNCServer(t)
	t.Setenv("JAVSP_XDESKTOP_CONTROL", controlPath)
	t.Setenv("JAVSP_GOOGLE_VNC_HOST", "127.0.0.1")
	t.Setenv("JAVSP_GOOGLE_VNC_PORT", vnc.port())

	hub := NewDesktopHub()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ServeVNC(w, r, VNCProxyConfig{
			Hub: hub, Allowed: func() bool { return true }, SessionID: "sess-e2e",
			// DialVNC/EnsureDesktop intentionally nil: the production
			// DefaultVNCDial + EnsureDesktop paths must be exercised.
		})
	}))
	defer server.Close()

	// RFC 6455 sample key -> well-known accept token.
	key := "dGhlIHNhbXBsZSBub25jZQ=="
	client, response := dialWS(t, server.URL, "/api/manual-browser/sess-e2e/desktop", key, []string{"binary"})
	if response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("handshake status = %d, want 101", response.StatusCode)
	}
	if got := response.Header.Get("Sec-WebSocket-Accept"); got != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("Sec-WebSocket-Accept = %q, want RFC 6455 sample token", got)
	}
	if got := response.Header.Get("Sec-WebSocket-Protocol"); got != "binary" {
		t.Fatalf("Sec-WebSocket-Protocol = %q, want binary (noVNC subprotocol)", got)
	}
	if !owner.saw("vnc-start") {
		t.Fatal("desktop owner must receive vnc-start before the viewer connects")
	}

	// x11vnc -> noVNC: the RFB banner arrives as one unmasked binary frame.
	op, payload := client.readFrame()
	if op != wsOpBinary || string(payload) != "RFB 003.008\n" {
		t.Fatalf("RFB banner frame = op %d %q", op, payload)
	}
	// noVNC -> x11vnc: the client version reply is forwarded verbatim and the
	// echo proves the reverse direction carries the same bytes back.
	client.sendBinary([]byte("RFB 003.008\n"))
	op, payload = client.readFrame()
	if op != wsOpBinary || string(payload) != "RFB 003.008\n" {
		t.Fatalf("echo frame = op %d %q", op, payload)
	}
	// A larger framebuffer update chunk crosses the 126-byte extended length
	// boundary in both directions.
	big := make([]byte, 4096)
	for i := range big {
		big[i] = byte(i % 251)
	}
	client.sendBinary(big)
	op, payload = client.readFrame()
	if op != wsOpBinary || len(payload) != len(big) {
		t.Fatalf("big frame op %d len %d", op, len(payload))
	}
	for i := range big {
		if payload[i] != big[i] {
			t.Fatalf("big frame byte %d = %d, want %d", i, payload[i], big[i])
		}
	}

	// Revoke (session end / cancel / logout) closes the live viewer with 1008.
	hub.Revoke("sess-e2e")
	op, payload = client.readFrame()
	if op != wsOpClose || len(payload) < 2 || binary.BigEndian.Uint16(payload[:2]) != 1008 {
		t.Fatalf("revoke frame = op %d %q, want close 1008", op, payload)
	}
}

// TestServeVNCNoSubprotocolKeepsPlainHandshake: the shipped noVNC UI offers no
// subprotocol (wsProtocols defaults to []); the 101 response must then carry
// no Sec-WebSocket-Protocol header, exactly like the Python/uvicorn image.
func TestServeVNCNoSubprotocolKeepsPlainHandshake(t *testing.T) {
	vnc := startFakeVNCServer(t)
	t.Setenv("JAVSP_GOOGLE_VNC_HOST", "127.0.0.1")
	t.Setenv("JAVSP_GOOGLE_VNC_PORT", vnc.port())
	t.Setenv("JAVSP_XDESKTOP_CONTROL", filepath.Join(t.TempDir(), "absent.sock"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ServeVNC(w, r, VNCProxyConfig{
			Hub: NewDesktopHub(), Allowed: func() bool { return true }, SessionID: "sess-plain",
		})
	}))
	defer server.Close()
	client, response := dialWS(t, server.URL, "/desktop", "dGhlIHNhbXBsZSBub25jZQ==", nil)
	if response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("handshake status = %d, want 101", response.StatusCode)
	}
	if got := response.Header.Get("Sec-WebSocket-Protocol"); got != "" {
		t.Fatalf("Sec-WebSocket-Protocol = %q, want empty when none offered", got)
	}
	// The absent desktop owner never blocks a viewer when x11vnc already runs.
	op, payload := client.readFrame()
	if op != wsOpBinary || string(payload) != "RFB 003.008\n" {
		t.Fatalf("RFB banner frame = op %d %q", op, payload)
	}
}

// TestServeVNCUnsupportedSubprotocolIsNotSelected: a client offering only
// unsupported subprotocols gets no selection (RFC 6455: the server must not
// invent a protocol the client did not offer).
func TestServeVNCUnsupportedSubprotocolIsNotSelected(t *testing.T) {
	vnc := startFakeVNCServer(t)
	t.Setenv("JAVSP_GOOGLE_VNC_HOST", "127.0.0.1")
	t.Setenv("JAVSP_GOOGLE_VNC_PORT", vnc.port())
	t.Setenv("JAVSP_XDESKTOP_CONTROL", filepath.Join(t.TempDir(), "absent.sock"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ServeVNC(w, r, VNCProxyConfig{
			Hub: NewDesktopHub(), Allowed: func() bool { return true }, SessionID: "sess-other",
		})
	}))
	defer server.Close()
	_, response := dialWS(t, server.URL, "/desktop", "dGhlIHNhbXBsZSBub25jZQ==", []string{"chat.v2"})
	if response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("handshake status = %d, want 101", response.StatusCode)
	}
	if got := response.Header.Get("Sec-WebSocket-Protocol"); got != "" {
		t.Fatalf("Sec-WebSocket-Protocol = %q, want no selection for unsupported offers", got)
	}
}

// TestEnsureDesktopStaleControlSocket reproduces the NAS failure state: the
// control socket file exists but no supervisor is listening. EnsureDesktop
// must answer false (never hang), and a viewer must still reach an already
// running x11vnc.
func TestEnsureDesktopStaleControlSocket(t *testing.T) {
	controlPath := shortTempSocket(t, "javsp-vnc-stale-")
	if err := os.WriteFile(controlPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JAVSP_XDESKTOP_CONTROL", controlPath)
	t.Setenv("JAVSP_GOOGLE_VNC_HOST", "127.0.0.1")
	if EnsureDesktop(time.Second) {
		t.Fatal("a stale control socket without a live owner must answer false")
	}
	// A live owner answering ok flips the same call to true.
	_ = os.Remove(controlPath)
	owner := startFakeDesktopOwner(t, controlPath)
	if !EnsureDesktop(time.Second) {
		t.Fatal("a live desktop owner answering ok must start the desktop")
	}
	if !owner.saw("vnc-start") {
		t.Fatal("owner must receive vnc-start")
	}
}

// TestServeVNCSupersedeClosesPreviousViewer: only one VNC stream is alive at a
// time; a second authorized viewer supersedes the first with close 1008.
func TestServeVNCSupersedeClosesPreviousViewer(t *testing.T) {
	vnc := startFakeVNCServer(t)
	t.Setenv("JAVSP_GOOGLE_VNC_HOST", "127.0.0.1")
	t.Setenv("JAVSP_GOOGLE_VNC_PORT", vnc.port())
	t.Setenv("JAVSP_XDESKTOP_CONTROL", filepath.Join(t.TempDir(), "absent.sock"))
	hub := NewDesktopHub()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ServeVNC(w, r, VNCProxyConfig{
			Hub: hub, Allowed: func() bool { return true }, SessionID: "sess-switch",
		})
	}))
	defer server.Close()
	first, response := dialWS(t, server.URL, "/desktop", "dGhlIHNhbXBsZSBub25jZQ==", []string{"binary"})
	if response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("first handshake status = %d", response.StatusCode)
	}
	if op, payload := first.readFrame(); op != wsOpBinary || string(payload) != "RFB 003.008\n" {
		t.Fatalf("first viewer banner = op %d %q", op, payload)
	}
	second, response := dialWS(t, server.URL, "/desktop", "dGhlIHNhbXBsZSBub25jZQ==", []string{"binary"})
	if response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("second handshake status = %d", response.StatusCode)
	}
	op, payload := first.readFrame()
	if op != wsOpClose || len(payload) < 2 || binary.BigEndian.Uint16(payload[:2]) != 1008 {
		t.Fatalf("superseded viewer frame = op %d %q, want close 1008", op, payload)
	}
	if op, payload := second.readFrame(); op != wsOpBinary || string(payload) != "RFB 003.008\n" {
		t.Fatalf("second viewer banner = op %d %q", op, payload)
	}
}