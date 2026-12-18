package discovery

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	utls "github.com/refraction-networking/utls"
)

// TestCFHostAllowedScope pins the "PY direct reachable" allowlist: MissAV (and
// its per-session mirror hosts) take the fingerprinted transport, JavLibrary
// keeps its cookie/verification path and look-alike hosts never qualify.
func TestCFHostAllowedScope(t *testing.T) {
	allowed := []string{"missav.live", "MISSAV.LIVE", "missav.live.", "dm170.missav.live"}
	for _, host := range allowed {
		if !cfHostAllowed(host) {
			t.Fatalf("cfHostAllowed(%q) = false, want true", host)
		}
	}
	denied := []string{
		"f101w.com", "www.f101w.com", "javlibrary.com", "www.javlibrary.com",
		"notmissav.live", "missav.live.evil.com", "evil-missav.live", "",
	}
	for _, host := range denied {
		if cfHostAllowed(host) {
			t.Fatalf("cfHostAllowed(%q) = true, want false (JavLibrary/other hosts must stay on the classic path)", host)
		}
	}
}

// TestCFClientHelloShape pins the exact ClientHello the MissAV fast path sends:
// the uTLS Firefox preset with HTTP/1.1-only ALPN (no h2 offer), classic
// X25519/P-256/P-384/P-521 groups and no ML-KEM hybrid. Any dependency bump
// that changes the fingerprint breaks this test on purpose, because the whole
// point of the transport is a stable, non-Go-crypto/tls ClientHello.
func TestCFClientHelloShape(t *testing.T) {
	report, err := CFClientHelloReport("missav.live")
	if err != nil {
		t.Fatalf("CFClientHelloReport: %v", err)
	}
	if got := report["client_hello"]; got != "Firefox-120" {
		t.Fatalf("client_hello = %v, want Firefox-120", got)
	}
	alpn, _ := report["alpn"].([]string)
	if len(alpn) != 1 || alpn[0] != "http/1.1" {
		t.Fatalf("ALPN = %v, want only http/1.1 (requests never negotiates h2)", alpn)
	}
	groups, _ := report["groups"].([]string)
	wantGroups := "0x001d-0x0017-0x0018-0x0019-0x0100-0x0101" // X25519, P-256, P-384, P-521, ffdhe2048, ffdhe3072
	if got := strings.Join(groups, "-"); got != wantGroups {
		t.Fatalf("supported groups = %s, want %s", got, wantGroups)
	}
	for _, group := range groups {
		switch group {
		case "0x11ec", "0x6399", "0x639a": // ML-KEM hybrid / Kyber hybrids
			t.Fatalf("ClientHello must not offer %s (Go 1.24+ only, OpenSSL/requests does not)", group)
		}
	}
	version, _ := report["version"].(string)
	if version != "0x0303" {
		t.Fatalf("legacy_version = %s, want 0x0303", version)
	}
	wantJA3 := "0x0303," +
		"0x1301-0x1303-0x1302-0xc02b-0xc02f-0xcca9-0xcca8-0xc02c-0xc030-0xc00a-0xc009-0xc013-0xc014-0x009c-0x009d-0x002f-0x0035," +
		"0x0000-0x0017-0xff01-0x000a-0x000b-0x0023-0x0010-0x0005-0x0022-0x0033-0x002b-0x000d-0x002d-0x001c-0xfe0d," +
		"0x001d-0x0017-0x0018-0x0019-0x0100-0x0101," +
		"0"
	if ja3, _ := report["ja3"].(string); ja3 != wantJA3 {
		t.Fatalf("JA3 string drift:\n got %s\nwant %s", ja3, wantJA3)
	}
	if digest, _ := report["fingerprint"].(string); digest != "9fef75b0430808a99d1044428b36ba72" {
		t.Fatalf("fingerprint = %s, want 9fef75b0430808a99d1044428b36ba72 (pinned JA3-style digest)", digest)
	}
}

// TestCFClientHelloFingerprintRepeatable proves the ClientHello fingerprint is
// reproducible: two builds produce the same JA3-style fields and digest (only
// random/session/SNI bytes differ), and the SNI host does not change the
// fingerprint — the extension order is fixed, unlike utls' Chrome presets which
// shuffle extensions per connection.
func TestCFClientHelloFingerprintRepeatable(t *testing.T) {
	first, err := CFClientHelloReport("missav.live")
	if err != nil {
		t.Fatalf("first report: %v", err)
	}
	second, err := CFClientHelloReport("missav.live")
	if err != nil {
		t.Fatalf("second report: %v", err)
	}
	if first["ja3"] != second["ja3"] || first["fingerprint"] != second["fingerprint"] {
		t.Fatalf("fingerprint not repeatable:\n%v\n%v", first["ja3"], second["ja3"])
	}
	if first["raw_sha256"] == second["raw_sha256"] {
		t.Fatalf("raw ClientHello identical across builds; expected per-connection random/session bytes")
	}
	other, err := CFClientHelloReport("dm170.missav.live")
	if err != nil {
		t.Fatalf("mirror host report: %v", err)
	}
	if other["ja3"] != first["ja3"] || other["fingerprint"] != first["fingerprint"] {
		t.Fatalf("SNI host changed the fingerprint: %v vs %v", other["ja3"], first["ja3"])
	}
	// Three consecutive specs must all match, not just two.
	for i := 0; i < 3; i++ {
		again, err := CFClientHelloReport("missav.live")
		if err != nil {
			t.Fatalf("repeat %d: %v", i, err)
		}
		if again["extensions"].([]string) == nil || again["fingerprint"] != first["fingerprint"] {
			t.Fatalf("repeat %d fingerprint = %v, want %v", i, again["fingerprint"], first["fingerprint"])
		}
	}
}

// TestCFDialFingerprintsOnlyMissAV drives the dial hook against a local TLS
// server that maps both hostnames to 127.0.0.1: missav.live must come back as
// a uTLS connection with HTTP/1.1 negotiated, while f101w.com (JavLibrary) must
// stay a classic crypto/tls connection.
func TestCFDialFingerprintsOnlyMissAV(t *testing.T) {
	cert, pool := testTLSCertificate(t, "missav.live", "f101w.com")
	serverConfig := &tls.Config{
		Certificates: []tls.Certificate{cert},
		NextProtos:   []string{"http/1.1"},
		MinVersion:   tls.VersionTLS12,
	}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", serverConfig)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				_ = conn.(*tls.Conn).Handshake()
				time.Sleep(50 * time.Millisecond)
				_ = conn.Close()
			}(conn)
		}
	}()

	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	resolve := func(host, port string) string { return "127.0.0.1" }
	configFor := func(host string) *utls.Config {
		return &utls.Config{
			ServerName: host, MinVersion: tls.VersionTLS12,
			NextProtos: []string{"http/1.1"}, RootCAs: pool,
		}
	}
	classic := &tls.Config{
		RootCAs: pool, MinVersion: tls.VersionTLS12,
		CurvePreferences: []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384, tls.CurveP521},
		NextProtos:       []string{"http/1.1"},
	}
	dial := cfDialTLSContext(5*time.Second, classic, configFor, resolve)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	uconn, err := dial(ctx, "tcp", net.JoinHostPort("missav.live", port))
	if err != nil {
		t.Fatalf("missav dial: %v", err)
	}
	defer uconn.Close()
	utlsConn, ok := uconn.(*utls.UConn)
	if !ok {
		t.Fatalf("missav.live connection = %T, want *utls.UConn (fingerprinted handshake)", uconn)
	}
	if state := utlsConn.ConnectionState(); state.NegotiatedProtocol != "http/1.1" {
		t.Fatalf("missav negotiated ALPN = %q, want http/1.1", state.NegotiatedProtocol)
	}

	javConn, err := dial(ctx, "tcp", net.JoinHostPort("f101w.com", port))
	if err != nil {
		t.Fatalf("javlibrary dial: %v", err)
	}
	defer javConn.Close()
	if _, isUTLS := javConn.(*utls.UConn); isUTLS {
		t.Fatalf("f101w.com (JavLibrary) must not use the uTLS fingerprint transport")
	}
	if _, isStd := javConn.(*tls.Conn); !isStd {
		t.Fatalf("f101w.com connection = %T, want *tls.Conn", javConn)
	}
}

func testTLSCertificate(t *testing.T, hosts ...string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: hosts[0]},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              hosts,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: cert}, pool
}

// TestMissAVDirectSuccessIsNotVerification pins the product outcome of the
// MissAV fast path: when the direct read answers 200 with ranking cards the
// stored chart is a normal fetch (stale=false, no error_code, import_origin
// never "verification"), so the UI shows neither the "来源站要求人机验证"
// badge nor the auto-verification banner.
func TestMissAVDirectSuccessIsNotVerification(t *testing.T) {
	card := func(code string) string {
		return `<div class="thumbnail group"><a href="/cn/` + strings.ToLower(code) + `" alt="` + code + `">` +
			`<img data-src="https://cdn.surrit.com/a.jpg" alt="` + code + `"></a>` +
			`<div class="text-secondary">` + code + ` title</div></div>`
	}
	page := `<html><body>` + card("ABC-001") + card("XYZ-009") + `</body></html>`
	client := NewClient(ClientConfig{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
			Body:       io.NopCloser(strings.NewReader(page)),
			Request:    req,
		}, nil
	})})
	cache := NewRankingCache(t.TempDir()+"/rankings-cache.json", func(string) (string, error) {
		return "", NewSourceError("来源抓取不可用", 0, "offline")
	})
	cache.FetchMore = client.FetchMoreHTML
	period := "weekly"
	chart, err := cache.Get("more_hot", &period, false)
	if err != nil {
		t.Fatalf("MissAV direct read: %v", err)
	}
	if chart["stale"] != false {
		t.Fatalf("stale = %v, want false", chart["stale"])
	}
	if chart["error"] != "" || chart["error_code"] != "" {
		t.Fatalf("error = %v / %v, want empty (no challenge, no verification badge)", chart["error"], chart["error_code"])
	}
	if origin, _ := chart["import_origin"].(string); origin == "verification" {
		t.Fatalf("import_origin = %q, want non-verification for a direct fast-path read", origin)
	}
	if chart["is_complete"] != true {
		t.Fatalf("is_complete = %v, want true", chart["is_complete"])
	}
	items, _ := chart["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("items = %d, want 2", len(items))
	}
	if _, exists := chart["verification"]; exists {
		t.Fatalf("direct success must not attach a verification payload: %#v", chart["verification"])
	}
}
