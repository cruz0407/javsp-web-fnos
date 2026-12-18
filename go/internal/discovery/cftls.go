package discovery

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	utls "github.com/refraction-networking/utls"
)

// This file owns the Cloudflare-compatible direct transport for the sources
// that the Python arm reads with plain `requests` (no challenge): MissAV. Go's
// crypto/tls ClientHello is fingerprinted differently from OpenSSL/requests
// (JA3/JA4 extension set) and is answered with a 403 CF challenge even when
// method, headers, ALPN and curves match, so this path dials with uTLS and a
// pinned browser ClientHello instead.
//
// JavLibrary never uses this transport: its reads stay on the cookie +
// verification path (cf_cookie passthrough, challenge -> manual browser), and
// only hosts in cfDirectHosts are fingerprinted here.

// cfDirectHosts lists the hosts whose direct reads are "PY direct reachable"
// and therefore must bypass Cloudflare on the fast path. JavLibrary
// (f101w.com/javlibrary.com) is deliberately absent.
var cfDirectHosts = []string{"missav.live"}

// cfClientHelloID is the uTLS fingerprint sent on the MissAV fast path.
// Firefox is used (not Chrome) because its ClientHello keeps a fixed
// extension order, while utls' Chrome presets shuffle extensions per
// connection; a deterministic ClientHello is what makes the fingerprint
// reproducible in tests/CI.
var cfClientHelloID = utls.HelloFirefox_Auto

// cfALPN is the only application protocol advertised on the MissAV direct
// path: the client speaks HTTP/1.1 there (like requests, which never
// negotiates h2), so the ClientHello must not offer h2 either.
var cfALPN = []string{"http/1.1"}

// cfHostAllowed reports whether host takes the fingerprinted direct transport.
func cfHostAllowed(host string) bool {
	clean := strings.ToLower(strings.TrimSpace(host))
	clean = strings.TrimSuffix(clean, ".")
	for _, domain := range cfDirectHosts {
		if clean == domain || strings.HasSuffix(clean, "."+domain) {
			return true
		}
	}
	return false
}

// cfUTLSConfig is the *utls.Config for the fingerprinted handshake: SNI host,
// TLS 1.2+, HTTP/1.1-only ALPN and certificate verification against the system
// roots (same trust store as the classic transport).
func cfUTLSConfig(host string) *utls.Config {
	return &utls.Config{
		ServerName: host,
		MinVersion: tls.VersionTLS12,
		MaxVersion: tls.VersionTLS13,
		NextProtos: append([]string(nil), cfALPN...),
	}
}

// cfClientHelloSpec builds the pinned ClientHello for host: the uTLS browser
// preset with SNI = host and the ALPN replacement. A fresh spec is built per
// connection because ApplyPreset fills the key-share data in place.
func cfClientHelloSpec(host string) (*utls.ClientHelloSpec, error) {
	spec, err := utls.UTLSIdToSpec(cfClientHelloID)
	if err != nil {
		return nil, err
	}
	alpn := append([]string(nil), cfALPN...)
	for _, extension := range spec.Extensions {
		switch ext := extension.(type) {
		case *utls.SNIExtension:
			ext.ServerName = host
		case *utls.ALPNExtension:
			ext.AlpnProtocols = alpn
		}
	}
	return &spec, nil
}

// cfDiscardConn is a net.Conn stub used to build a ClientHello without a
// socket (fingerprint report + tests). It never transmits anything.
type cfDiscardConn struct{}

func (cfDiscardConn) Read([]byte) (int, error)         { return 0, errors.New("cf discard conn") }
func (cfDiscardConn) Write(b []byte) (int, error)      { return len(b), nil }
func (cfDiscardConn) Close() error                     { return nil }
func (cfDiscardConn) LocalAddr() net.Addr              { return cfDiscardAddr("local") }
func (cfDiscardConn) RemoteAddr() net.Addr             { return cfDiscardAddr("remote") }
func (cfDiscardConn) SetDeadline(time.Time) error      { return nil }
func (cfDiscardConn) SetReadDeadline(time.Time) error  { return nil }
func (cfDiscardConn) SetWriteDeadline(time.Time) error { return nil }

type cfDiscardAddr string

func (a cfDiscardAddr) Network() string { return "tcp" }
func (a cfDiscardAddr) String() string  { return string(a) }

// cfClientHelloRaw marshals the ClientHello the direct MissAV path sends.
func cfClientHelloRaw(host string) ([]byte, error) {
	spec, err := cfClientHelloSpec(host)
	if err != nil {
		return nil, err
	}
	uconn := utls.UClient(cfDiscardConn{}, cfUTLSConfig(host), utls.HelloCustom)
	if err := uconn.ApplyPreset(spec); err != nil {
		return nil, err
	}
	if err := uconn.MarshalClientHello(); err != nil {
		return nil, err
	}
	raw := uconn.HandshakeState.Hello.Raw
	if len(raw) == 0 {
		return nil, errors.New("uTLS 未生成 ClientHello")
	}
	out := make([]byte, len(raw))
	copy(out, raw)
	return out, nil
}

// cfTLSHandshakeWithConfig runs the fingerprinted handshake over conn and
// returns the uTLS connection (it implements net.Conn for http.Transport); the
// timeout bounds the whole handshake. The config is injectable so tests can
// point it at a local TLS server with a test root CA.
func cfTLSHandshakeWithConfig(ctx context.Context, conn net.Conn, host string, cfg *utls.Config, timeout time.Duration) (net.Conn, error) {
	spec, err := cfClientHelloSpec(host)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if cfg == nil {
		cfg = cfUTLSConfig(host)
	}
	if cfg.ServerName == "" {
		cfg.ServerName = host
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else if timeout > 0 {
		_ = conn.SetDeadline(time.Now().Add(timeout))
	}
	uconn := utls.UClient(conn, cfg, utls.HelloCustom)
	if err := uconn.ApplyPreset(spec); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := uconn.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return uconn, nil
}

// cfDialTLSContext is the http.Transport DialTLSContext hook for the MissAV
// transport: direct dials to a cfDirectHosts host use the uTLS fingerprint;
// every other host on this transport falls back to the classic requests-shaped
// crypto/tls config (HTTP/1.1 ALPN, classic curves) so JavLibrary or any other
// site can never be switched to the fingerprint by accident.
//
// configFor (optional) overrides the uTLS config per host and resolve
// (optional) maps host to a dial address; both exist for tests only, production
// passes nil for each.
func cfDialTLSContext(connect time.Duration, classic *tls.Config, configFor func(host string) *utls.Config, resolve func(host, port string) string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			host, port = addr, "443"
		}
		dialAddr := addr
		if resolve != nil {
			dialAddr = net.JoinHostPort(resolve(host, port), port)
		}
		dialer := &net.Dialer{Timeout: connect, KeepAlive: 30 * time.Second}
		conn, err := dialer.DialContext(ctx, network, dialAddr)
		if err != nil {
			return nil, err
		}
		if !cfHostAllowed(host) {
			return classicTLSHandshake(ctx, conn, host, classic, connect)
		}
		cfg := cfUTLSConfig(host)
		if configFor != nil {
			cfg = configFor(host)
		}
		return cfTLSHandshakeWithConfig(ctx, conn, host, cfg, connect)
	}
}

// classicTLSHandshake is the pre-uTLS requests-shaped handshake (HTTP/1.1
// ALPN + classic OpenSSL curves) used for hosts outside cfDirectHosts.
func classicTLSHandshake(ctx context.Context, conn net.Conn, host string, classic *tls.Config, timeout time.Duration) (net.Conn, error) {
	var cfg *tls.Config
	if classic != nil {
		cfg = classic.Clone()
	} else {
		cfg = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	if cfg.ServerName == "" {
		cfg.ServerName = host
	}
	if cfg.MinVersion == 0 {
		cfg.MinVersion = tls.VersionTLS12
	}
	if len(cfg.NextProtos) == 0 {
		cfg.NextProtos = append([]string(nil), cfALPN...)
	}
	tlsConn := tls.Client(conn, cfg)
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else if timeout > 0 {
		_ = conn.SetDeadline(time.Now().Add(timeout))
	}
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return tlsConn, nil
}

// CFClientHelloReport describes the ClientHello the MissAV direct transport
// sends, so the fingerprint can be asserted in tests and CI without a
// network round trip. "fingerprint" is a JA3-style digest over exactly the
// fields Cloudflare's bot rules observe: TLS version, cipher suites, extension
// types, supported groups and ALPN (GREASE, SNI and random fields excluded).
func CFClientHelloReport(host string) (map[string]any, error) {
	if host == "" {
		host = "missav.live"
	}
	raw, err := cfClientHelloRaw(host)
	if err != nil {
		return nil, err
	}
	fp, err := ParseClientHelloFingerprint(raw)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"client_hello": cfClientHelloID.Client + "-" + cfClientHelloID.Version,
		"fingerprint":  fp.Digest,
		"ja3":          fp.JA3,
		"version":      fp.Version,
		"ciphers":      fp.Ciphers,
		"extensions":   fp.Extensions,
		"groups":       fp.Groups,
		"alpn":         fp.ALPN,
		"points":       fp.Points,
		"bytes":        len(raw),
		"raw_sha256":   fp.RawSHA256,
	}, nil
}

// ClientHelloFingerprint is the parsed subset of a ClientHello that JA3/JA4
// style fingerprints are computed from.
type ClientHelloFingerprint struct {
	Version           string
	Ciphers           []string
	Extensions        []string
	Groups            []string
	Points            []string
	ALPN              []string
	JA3               string
	Digest            string
	RawSHA256         string
	SupportedVersions []string
}

func fingerprintField(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return strings.Join(values, "-")
}

// ParseClientHelloFingerprint parses a marshalled ClientHello handshake
// message (as uTLS stores it in HandshakeState.Hello.Raw) into the fields a
// JA3-style fingerprint uses. GREASE values are dropped.
func ParseClientHelloFingerprint(raw []byte) (*ClientHelloFingerprint, error) {
	if len(raw) < 4 || raw[0] != 1 {
		return nil, errors.New("不是 ClientHello 握手消息")
	}
	body := raw[4:]
	if len(body) < 2+32+1 {
		return nil, errors.New("ClientHello 长度不足")
	}
	cursor := 0
	version := binary.BigEndian.Uint16(body[cursor : cursor+2])
	cursor += 2 + 32 // legacy_version + random
	sessionLen := int(body[cursor])
	cursor++
	if cursor+sessionLen > len(body) {
		return nil, errors.New("ClientHello session id 越界")
	}
	cursor += sessionLen
	if cursor+2 > len(body) {
		return nil, errors.New("ClientHello cipher suites 缺失")
	}
	cipherLen := int(binary.BigEndian.Uint16(body[cursor : cursor+2]))
	cursor += 2
	if cursor+cipherLen > len(body) {
		return nil, errors.New("ClientHello cipher suites 越界")
	}
	ciphers := []string{}
	for i := 0; i+1 < cipherLen; i += 2 {
		value := binary.BigEndian.Uint16(body[cursor+i : cursor+i+2])
		if isGREASEUint16(value) {
			continue
		}
		ciphers = append(ciphers, fmt.Sprintf("0x%04x", value))
	}
	cursor += cipherLen
	if cursor >= len(body) {
		return nil, errors.New("ClientHello 压缩方式缺失")
	}
	compLen := int(body[cursor])
	cursor++
	if cursor+compLen > len(body) {
		return nil, errors.New("ClientHello 压缩方式越界")
	}
	cursor += compLen
	extensions := []string{}
	groups := []string{}
	points := []string{}
	alpn := []string{}
	supportedVersions := []string{}
	var extLen int
	if cursor+2 <= len(body) {
		extLen = int(binary.BigEndian.Uint16(body[cursor : cursor+2]))
		cursor += 2
	}
	end := cursor + extLen
	if end > len(body) {
		return nil, errors.New("ClientHello 扩展越界")
	}
	for cursor+4 <= end {
		extType := binary.BigEndian.Uint16(body[cursor : cursor+2])
		extSize := int(binary.BigEndian.Uint16(body[cursor+2 : cursor+4]))
		cursor += 4
		if cursor+extSize > end {
			return nil, errors.New("ClientHello 扩展体越界")
		}
		extBody := body[cursor : cursor+extSize]
		cursor += extSize
		if isGREASEUint16(extType) {
			continue
		}
		extensions = append(extensions, fmt.Sprintf("0x%04x", extType))
		switch extType {
		case 0x000a: // supported_groups
			if len(extBody) >= 2 {
				listLen := int(binary.BigEndian.Uint16(extBody[:2]))
				for i := 0; i+1 < listLen && 2+i+1 < len(extBody); i += 2 {
					group := binary.BigEndian.Uint16(extBody[2+i : 2+i+2])
					if !isGREASEUint16(group) {
						groups = append(groups, fmt.Sprintf("0x%04x", group))
					}
				}
			}
		case 0x000d: // signature_algorithms
			// kept for completeness; JA3 does not include it.
		case 0x0010: // ALPN
			if len(extBody) >= 2 {
				listLen := int(binary.BigEndian.Uint16(extBody[:2]))
				pos := 2
				for pos < 2+listLen && pos < len(extBody) {
					nameLen := int(extBody[pos])
					pos++
					if pos+nameLen > len(extBody) {
						break
					}
					alpn = append(alpn, string(extBody[pos:pos+nameLen]))
					pos += nameLen
				}
			}
		case 0x000b: // ec_point_formats
			if len(extBody) >= 1 {
				listLen := int(extBody[0])
				for i := 0; i < listLen && 1+i < len(extBody); i++ {
					points = append(points, fmt.Sprintf("%d", extBody[1+i]))
				}
			}
		case 0x002b: // supported_versions
			if len(extBody) >= 1 {
				listLen := int(extBody[0])
				for i := 0; i+1 < listLen && 1+i+1 < len(extBody); i += 2 {
					v := binary.BigEndian.Uint16(extBody[1+i : 1+i+2])
					if !isGREASEUint16(v) {
						supportedVersions = append(supportedVersions, fmt.Sprintf("0x%04x", v))
					}
				}
			}
		}
	}
	fp := &ClientHelloFingerprint{
		Version:           fmt.Sprintf("0x%04x", version),
		Ciphers:           ciphers,
		Extensions:        extensions,
		Groups:            groups,
		Points:            points,
		ALPN:              alpn,
		SupportedVersions: supportedVersions,
	}
	fp.JA3 = strings.Join([]string{
		fp.Version,
		fingerprintField(fp.Ciphers),
		fingerprintField(fp.Extensions),
		fingerprintField(fp.Groups),
		fingerprintField(fp.Points),
	}, ",")
	sum := sha256.Sum256([]byte(fp.JA3))
	fp.Digest = hex.EncodeToString(sum[:16])
	rawSum := sha256.Sum256(raw)
	fp.RawSHA256 = hex.EncodeToString(rawSum[:])
	return fp, nil
}

// isGREASEUint16 matches RFC 8701 GREASE values (0x0a0a, 0x1a1a, ...).
func isGREASEUint16(value uint16) bool {
	return value&0x0f0f == 0x0a0a
}
