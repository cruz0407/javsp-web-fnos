package sidecar

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

// WebSocket opcodes (RFC 6455).
const (
	wsOpContinuation = 0x0
	wsOpText         = 0x1
	wsOpBinary       = 0x2
	wsOpClose        = 0x8
	wsOpPing         = 0x9
	wsOpPong         = 0xA
	wsGUID           = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	wsMaxFrame       = 16 * 1024 * 1024
)

var sessionIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// OriginAllowed mirrors login_security.origin_allowed.
func OriginAllowed(origin, host string) bool {
	if origin == "" {
		return true
	}
	source, err := url.Parse(origin)
	if err != nil || (source.Scheme != "http" && source.Scheme != "https") || source.Hostname() == "" || source.User != nil {
		return false
	}
	target, err := url.Parse("//" + host)
	if err != nil || target.Hostname() == "" || target.User != nil {
		return false
	}
	if !strings.EqualFold(source.Hostname(), target.Hostname()) {
		return false
	}
	sourcePort := source.Port()
	if sourcePort == "" {
		if source.Scheme == "https" {
			sourcePort = "443"
		} else {
			sourcePort = "80"
		}
	}
	targetPort := target.Port()
	if targetPort != "" {
		return sourcePort == targetPort
	}
	if source.Scheme == "https" {
		return sourcePort == "443"
	}
	return sourcePort == "80"
}

// wsConn is a minimal RFC 6455 server connection (stdlib-only: go.mod has no
// websocket dependency). Client frames are unmasked; server frames unmasked.
type wsConn struct {
	conn    net.Conn
	br      *bufio.Reader
	writeMu sync.Mutex
	closed  bool
}

func wsAcceptKey(key string) string {
	sum := sha1.Sum([]byte(strings.TrimSpace(key) + wsGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func upgradeWebSocket(w http.ResponseWriter, r *http.Request) (*wsConn, error) {
	if r.Method != http.MethodGet {
		return nil, errors.New("method not allowed")
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
		!headerContainsToken(r.Header.Get("Connection"), "upgrade") {
		return nil, errors.New("websocket upgrade required")
	}
	if r.Header.Get("Sec-WebSocket-Version") != "13" {
		return nil, errors.New("websocket version unsupported")
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	if strings.TrimSpace(key) == "" {
		return nil, errors.New("websocket key missing")
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		return nil, errors.New("websocket hijack unsupported")
	}
	conn, buf, err := hijacker.Hijack()
	if err != nil {
		return nil, err
	}
	response := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + wsAcceptKey(key) + "\r\n"
	if subprotocol := wsSelectSubprotocol(r.Header.Get("Sec-WebSocket-Protocol")); subprotocol != "" {
		response += "Sec-WebSocket-Protocol: " + subprotocol + "\r\n"
	}
	response += "\r\n"
	if _, err := conn.Write([]byte(response)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &wsConn{conn: conn, br: buf.Reader}, nil
}

func headerContainsToken(value, token string) bool {
	for _, part := range strings.Split(value, ",") {
		if strings.EqualFold(strings.TrimSpace(part), token) {
			return true
		}
	}
	return false
}

// wsSelectSubprotocol picks the subprotocol this proxy serves from the
// client's offer (RFC 6455 §4.2.2). noVNC clients that require the binary
// subprotocol fail the handshake unless the server echoes it; the shipped
// noVNC UI offers none, and then no header is sent (Python/uvicorn parity).
// Unsupported offers are never answered with an invented protocol.
func wsSelectSubprotocol(offers string) string {
	for _, part := range strings.Split(offers, ",") {
		if strings.TrimSpace(part) == "binary" {
			return "binary"
		}
	}
	return ""
}

func (c *wsConn) readFrame() (opcode byte, masked bool, payload []byte, err error) {
	var header [2]byte
	if _, err = io.ReadFull(c.br, header[:]); err != nil {
		return 0, false, nil, err
	}
	fin := header[0]&0x80 != 0
	opcode = header[0] & 0x0F
	masked = header[1]&0x80 != 0
	length := int64(header[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err = io.ReadFull(c.br, ext[:]); err != nil {
			return 0, false, nil, err
		}
		length = int64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err = io.ReadFull(c.br, ext[:]); err != nil {
			return 0, false, nil, err
		}
		length = int64(binary.BigEndian.Uint64(ext[:]))
	}
	if length < 0 || length > wsMaxFrame {
		return 0, false, nil, errors.New("websocket 帧过大")
	}
	var mask [4]byte
	if masked {
		if _, err = io.ReadFull(c.br, mask[:]); err != nil {
			return 0, false, nil, err
		}
	}
	payload = make([]byte, length)
	if _, err = io.ReadFull(c.br, payload); err != nil {
		return 0, false, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	if !fin {
		// Fragmented message: caller handles continuation via readMessage.
		return opcode | 0x80, masked, payload, nil // set FIN bit marker in opcode high bit
	}
	return opcode, masked, payload, nil
}

// ReadMessage returns the next complete text/binary message. Control frames
// (ping/pong/close) are returned as opcode+payload for the caller loop.
func (c *wsConn) ReadMessage() (byte, []byte, error) {
	var currentOp byte
	var buffer []byte
	for {
		op, _, payload, err := c.readFrame()
		if err != nil {
			return 0, nil, err
		}
		fragmented := op&0x80 != 0
		op &= 0x7F
		switch op {
		case wsOpClose, wsOpPing, wsOpPong:
			return op, payload, nil
		case wsOpText, wsOpBinary:
			currentOp = op
			buffer = append(buffer[:0], payload...)
			if !fragmented {
				return currentOp, buffer, nil
			}
		case wsOpContinuation:
			buffer = append(buffer, payload...)
			if len(buffer) > wsMaxFrame {
				return 0, nil, errors.New("websocket 帧过大")
			}
			if !fragmented {
				if currentOp == 0 {
					return 0, nil, errors.New("websocket 分片格式无效")
				}
				return currentOp, buffer, nil
			}
		default:
			return 0, nil, errors.New("websocket 操作码不受支持")
		}
	}
}

func (c *wsConn) writeFrame(opcode byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed {
		return errors.New("websocket closed")
	}
	var header [10]byte
	header[0] = 0x80 | opcode
	n := 2
	switch {
	case len(payload) < 126:
		header[1] = byte(len(payload))
	case len(payload) <= 0xFFFF:
		header[1] = 126
		binary.BigEndian.PutUint16(header[2:4], uint16(len(payload)))
		n = 4
	default:
		header[1] = 127
		binary.BigEndian.PutUint64(header[2:10], uint64(len(payload)))
		n = 10
	}
	if _, err := c.conn.Write(header[:n]); err != nil {
		return err
	}
	if len(payload) > 0 {
		if _, err := c.conn.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

func (c *wsConn) SendBinary(payload []byte) error { return c.writeFrame(wsOpBinary, payload) }
func (c *wsConn) SendText(payload []byte) error   { return c.writeFrame(wsOpText, payload) }

func (c *wsConn) Close(code uint16, reason string) {
	if c == nil {
		return
	}
	c.writeMu.Lock()
	if c.closed {
		c.writeMu.Unlock()
		return
	}
	c.closed = true
	c.writeMu.Unlock()
	payload := make([]byte, 2+len(reason))
	binary.BigEndian.PutUint16(payload[:2], code)
	copy(payload[2:], reason)
	_ = c.writeFrameDirect(wsOpClose, payload)
	_ = c.conn.Close()
}

func (c *wsConn) writeFrameDirect(opcode byte, payload []byte) error {
	var header [10]byte
	header[0] = 0x80 | opcode
	n := 2
	if len(payload) < 126 {
		header[1] = byte(len(payload))
	} else if len(payload) <= 0xFFFF {
		header[1] = 126
		binary.BigEndian.PutUint16(header[2:4], uint16(len(payload)))
		n = 4
	} else {
		header[1] = 127
		binary.BigEndian.PutUint64(header[2:10], uint64(len(payload)))
		n = 10
	}
	if _, err := c.conn.Write(header[:n]); err != nil {
		return err
	}
	_, err := c.conn.Write(payload)
	return err
}

// DesktopViewer represents one noVNC websocket viewer.
type DesktopViewer struct {
	SessionID string
	conn      *wsConn
	done      chan struct{}
	once      sync.Once
}

func (v *DesktopViewer) markDone() { v.once.Do(func() { close(v.done) }) }

// DesktopHub mirrors vnc_proxy.DesktopHub: only one VNC stream is alive at a
// time so a switched session never shares a screen.
type DesktopHub struct {
	mu      sync.Mutex
	current *DesktopViewer
}

func NewDesktopHub() *DesktopHub { return &DesktopHub{} }

func (h *DesktopHub) Claim(sessionID string, conn *wsConn) *DesktopViewer {
	viewer := &DesktopViewer{SessionID: sessionID, conn: conn, done: make(chan struct{})}
	h.mu.Lock()
	previous := h.current
	h.current = viewer
	h.mu.Unlock()
	if previous != nil {
		if previous.conn != nil {
			previous.conn.Close(1008, "superseded")
		}
		previous.markDone()
	}
	return viewer
}

func (h *DesktopHub) Release(viewer *DesktopViewer) {
	h.mu.Lock()
	if h.current == viewer {
		h.current = nil
	}
	h.mu.Unlock()
	viewer.markDone()
}

func (h *DesktopHub) Superseded(viewer *DesktopViewer) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.current != viewer
}

// Revoke closes the live desktop for sessionID (or any session when empty).
func (h *DesktopHub) Revoke(sessionID string) {
	h.mu.Lock()
	viewer := h.current
	h.mu.Unlock()
	if viewer == nil || (sessionID != "" && viewer.SessionID != sessionID) {
		return
	}
	if viewer.conn != nil {
		viewer.conn.Close(1008, "revoked")
	}
	viewer.markDone()
}

// DesktopManaged reports whether the VNC server is inside this container
// (JAVSP_GOOGLE_VNC_HOST defaults to 127.0.0.1).
func DesktopManaged() bool {
	host := strings.ToLower(strings.TrimSpace(os.Getenv("JAVSP_GOOGLE_VNC_HOST")))
	if host == "" {
		host = "127.0.0.1"
	}
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

// EnsureDesktop asks the desktop supervisor to start x11vnc over its control
// unix socket; never blocks a viewer on its own failure (vnc_proxy.ensure_desktop).
func EnsureDesktop(timeout time.Duration) bool {
	if !DesktopManaged() {
		return false
	}
	if timeout <= 0 {
		timeout = 12 * time.Second
	}
	path := os.Getenv("JAVSP_XDESKTOP_CONTROL")
	if path == "" {
		path = "/tmp/javsp-xdesktop.sock"
	}
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		return false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if _, err := conn.Write([]byte("vnc-start\n")); err != nil {
		return false
	}
	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	if err != nil {
		return false
	}
	return strings.HasPrefix(string(buf[:n]), "ok")
}

// VNCProxyConfig wires the noVNC websocket endpoint's dependencies.
type VNCProxyConfig struct {
	Hub           *DesktopHub
	Allowed       func() bool
	SessionID     string
	DialVNC       func() (net.Conn, error)
	EnsureDesktop func() bool
	// DesktopWait bounds how long the viewer waits for a desktop supervisor /
	// x11vnc that is still starting (the entrypoint no longer gates exec on
	// it); 0 selects the production default of 12s.
	DesktopWait time.Duration
}

// DefaultVNCDial dials JAVSP_GOOGLE_VNC_HOST:JAVSP_GOOGLE_VNC_PORT (5900).
func DefaultVNCDial() (net.Conn, error) {
	host := os.Getenv("JAVSP_GOOGLE_VNC_HOST")
	if host == "" {
		host = "127.0.0.1"
	}
	port := os.Getenv("JAVSP_GOOGLE_VNC_PORT")
	if port == "" {
		port = "5900"
	}
	return net.DialTimeout("tcp", net.JoinHostPort(host, port), 5*time.Second)
}

// ServeVNC handles a noVNC websocket: authorization, single-viewer claim,
// ensure_desktop, accept, then bidirectional forwarding with continuous revoke
// checks (vnc_proxy.forward_vnc). The browser session itself stays in Python;
// Go only proxies bytes and enforces scope/token/session authorization.
func ServeVNC(w http.ResponseWriter, r *http.Request, cfg VNCProxyConfig) {
	allowed := cfg.Allowed
	if allowed == nil {
		allowed = func() bool { return false }
	}
	if !allowed() {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	hub := cfg.Hub
	if hub == nil {
		hub = defaultDesktopHub
	}
	dial := cfg.DialVNC
	if dial == nil {
		dial = DefaultVNCDial
	}
	ensure := cfg.EnsureDesktop
	if ensure == nil {
		ensure = func() bool { return EnsureDesktop(12 * time.Second) }
	}
	// Claim before upgrading: a superseded previous viewer is closed and the
	// new viewer only becomes current once authorized.
	viewer := hub.Claim(cfg.SessionID, nil)
	defer hub.Release(viewer)
	wait := cfg.DesktopWait
	if wait <= 0 {
		wait = 12 * time.Second
	}
	deadline := time.Now().Add(wait)
	var tcpConn net.Conn
	for {
		if hub.Superseded(viewer) || !allowed() {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		ensure()
		if hub.Superseded(viewer) || !allowed() {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		conn, dialErr := dial()
		if dialErr == nil {
			tcpConn = conn
			break
		}
		if time.Now().After(deadline) {
			http.Error(w, "vnc unavailable", http.StatusBadGateway)
			return
		}
		// The desktop supervisor / x11vnc can still be starting after a
		// container restart: keep asking until the bounded wait expires so the
		// first viewer connects instead of failing during the startup window.
		time.Sleep(150 * time.Millisecond)
	}
	defer tcpConn.Close()
	if hub.Superseded(viewer) || !allowed() {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	ws, err := upgradeWebSocket(w, r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	hub.mu.Lock()
	viewer.conn = ws
	hub.mu.Unlock()
	if hub.Superseded(viewer) || !allowed() {
		ws.Close(1008, "forbidden")
		return
	}
	usable := func() bool { return !hub.Superseded(viewer) && allowed() }
	defer ws.Close(1000, "")

	done := make(chan struct{}, 3)
	go func() { // inbound: websocket -> tcp
		defer func() { done <- struct{}{} }()
		for {
			op, payload, err := ws.ReadMessage()
			if err != nil {
				return
			}
			if !usable() {
				return
			}
			switch op {
			case wsOpClose:
				return
			case wsOpPing:
				_ = ws.writeFrame(wsOpPong, payload)
				continue
			case wsOpPong:
				continue
			case wsOpText, wsOpBinary:
				if len(payload) == 0 {
					continue
				}
				if _, err := tcpConn.Write(payload); err != nil {
					return
				}
			}
		}
	}()
	go func() { // outbound: tcp -> websocket
		defer func() { done <- struct{}{} }()
		buf := make([]byte, 65536)
		for {
			n, err := tcpConn.Read(buf)
			if n > 0 {
				if !usable() {
					return
				}
				if err := ws.SendBinary(buf[:n]); err != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	go func() { // watch: continuously revocable
		defer func() { done <- struct{}{} }()
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for range ticker.C {
			if !usable() {
				ws.Close(1008, "revoked")
				return
			}
		}
	}()
	<-done
	_ = tcpConn.Close()
}

var defaultDesktopHub = NewDesktopHub()

// DefaultDesktopHub returns the process-wide noVNC hub (revoke on session end).
func DefaultDesktopHub() *DesktopHub { return defaultDesktopHub }

// DesktopHandler serves GET /api/manual-browser/{session_id}/desktop. The
// caller supplies role/session authorization through authorized; origin is
// checked here exactly like manual_browser_api.desktop.
type DesktopHandler struct {
	Hub        *DesktopHub
	Backend    BrowserBackend
	Authorized func(r *http.Request) bool // admin session cookie check
}

func (h *DesktopHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/manual-browser/"), "/")
	sessionID := strings.TrimSuffix(path, "/desktop")
	if !sessionIDRE.MatchString(sessionID) || !strings.HasSuffix(path, "/desktop") {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	origin := r.Header.Get("Origin")
	if origin != "" && !OriginAllowed(origin, r.Host) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	allowed := func() bool {
		if h.Authorized != nil && !h.Authorized(r) {
			return false
		}
		if h.Backend == nil {
			return false
		}
		return h.Backend.BrowserActive(r.Context(), sessionID)
	}
	ServeVNC(w, r, VNCProxyConfig{Hub: h.Hub, Allowed: allowed, SessionID: sessionID})
}
