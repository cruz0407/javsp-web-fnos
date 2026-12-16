package httpsrv

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeSelfSignedCert(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath := filepath.Join(dir, "server.crt")
	keyPath := filepath.Join(dir, "server.key")
	certOut, err := os.Create(certPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = pem.Encode(certOut, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	_ = certOut.Close()
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyOut, err := os.Create(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = pem.Encode(keyOut, &pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	_ = keyOut.Close()
	return certPath, keyPath
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func TestPlanListenersMatchesEntryTLS(t *testing.T) {
	cert, key := writeSelfSignedCert(t)
	missing := filepath.Join(t.TempDir(), "missing.key")

	plain, err := PlanListenersFromMap(map[string]string{"JAVSP_WEB_TLS_CERTFILE": "", "JAVSP_WEB_TLS_KEYFILE": " "})
	if err != nil {
		t.Fatalf("plain HTTP must need no TLS settings: %v", err)
	}
	if plain.Host != "127.0.0.1" || plain.HTTPPort != 8090 || plain.TLSPort != 0 || plain.DualTLS() ||
		len(plain.TLSOptions()) != 0 {
		t.Fatalf("plain plan: %+v", plain)
	}
	if InternalSchemeFrom(func(string) string { return "" }) != "http" {
		t.Fatal("plain internal scheme must be http")
	}
	if TLSEnabledFrom(func(string) string { return "" }) {
		t.Fatal("plain TLS must be disabled")
	}

	dualMap := map[string]string{
		CERT_ENV: cert, KEY_ENV: key, PORT_ENV: "8090", TLS_PORT_ENV: "8091",
	}
	dual, err := PlanListenersFromMap(dualMap)
	if err != nil {
		t.Fatal(err)
	}
	if !dual.DualTLS() || dual.Host != "127.0.0.1" || dual.HTTPPort != 8090 || dual.TLSPort != 8091 {
		t.Fatalf("dual plan: %+v", dual)
	}
	if options := dual.TLSOptions(); options["ssl_certfile"] != cert || options["ssl_keyfile"] != key {
		t.Fatalf("dual tls options: %v", options)
	}
	if !DualTLSEnabledFrom(func(k string) string { return dualMap[k] }) {
		t.Fatal("dual tls not detected")
	}
	if InternalSchemeFrom(func(k string) string { return dualMap[k] }) != "http" {
		t.Fatal("dual internal scheme must be http")
	}

	singleMap := map[string]string{CERT_ENV: cert, KEY_ENV: key, PORT_ENV: "8443"}
	single, err := PlanListenersFromMap(singleMap)
	if err != nil {
		t.Fatal(err)
	}
	if single.DualTLS() || single.HTTPPort != 8443 || single.TLSPort != 0 ||
		InternalSchemeFrom(func(k string) string { return singleMap[k] }) != "https" {
		t.Fatalf("single TLS plan: %+v", single)
	}

	errorCases := []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{TLS_PORT_ENV: "8091"}, "必须同时设置"},
		{map[string]string{CERT_ENV: cert, KEY_ENV: key, PORT_ENV: "8090", TLS_PORT_ENV: "8090"}, "不能与"},
		{map[string]string{CERT_ENV: cert, KEY_ENV: key, TLS_PORT_ENV: "https"}, "1-65535"},
		{map[string]string{CERT_ENV: cert, KEY_ENV: key, TLS_PORT_ENV: "70000"}, "1-65535"},
		{map[string]string{CERT_ENV: cert, KEY_ENV: ""}, "必须同时设置"},
		{map[string]string{CERT_ENV: "", KEY_ENV: key}, "必须同时设置"},
		{map[string]string{CERT_ENV: cert, KEY_ENV: missing}, KEY_ENV},
		{map[string]string{CERT_ENV: filepath.Join(t.TempDir(), "missing.crt"), KEY_ENV: key}, CERT_ENV},
	}
	for _, c := range errorCases {
		_, err := PlanListenersFromMap(c.env)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("env %v: expected error containing %q, got %v", c.env, c.want, err)
		}
	}
}

func waitHealthy(t *testing.T, url string, tlsConfig *tls.Config) {
	t.Helper()
	client := &http.Client{Timeout: 200 * time.Millisecond}
	if tlsConfig != nil {
		client.Transport = &http.Transport{TLSClientConfig: tlsConfig}
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := client.Get(url)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("listener %s did not become healthy", url)
}

func TestDualListenersShareSessionStore(t *testing.T) {
	cert, key := writeSelfSignedCert(t)
	httpPort, tlsPort := freePort(t), freePort(t)
	store := NewMemoryUserStore()
	if _, err := store.UpsertUser("alice", "pw", "operator"); err != nil {
		t.Fatal(err)
	}
	srv := New(Deps{
		Users: store, WebDir: writeTestWeb(t), DataDir: t.TempDir(),
		TrustedProxies: map[string]bool{},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ctx, ListenerPlan{
			Host: "127.0.0.1", HTTPPort: httpPort, TLSPort: tlsPort, CertFile: cert, KeyFile: key,
		})
	}()
	httpBase := "http://127.0.0.1:" + itoa(httpPort)
	httpsBase := "https://127.0.0.1:" + itoa(tlsPort)
	waitHealthy(t, httpBase+"/health", nil)
	insecure := &tls.Config{InsecureSkipVerify: true} //nolint:gosec // test self-signed cert
	waitHealthy(t, httpsBase+"/health", insecure)

	httpClient := &http.Client{}
	httpsClient := &http.Client{Transport: &http.Transport{TLSClientConfig: insecure}}
	httpLogin, _ := doJSON(t, httpClient, "POST", httpBase+"/api/auth/login",
		map[string]string{"username": "alice", "password": "pw"}, nil)
	httpToken := cookieToken(cookieNamed(httpLogin, HTTP_SESSION_COOKIE))
	httpsLogin, _ := doJSON(t, httpsClient, "POST", httpsBase+"/api/auth/login",
		map[string]string{"username": "alice", "password": "pw"}, nil)
	secureToken := cookieToken(cookieNamed(httpsLogin, SESSION_COOKIE))
	if httpToken == "" || secureToken == "" {
		t.Fatalf("login cookies missing: http=%v https=%v", setCookieHeaders(httpLogin), setCookieHeaders(httpsLogin))
	}
	// Both listeners read the same in-memory session store.
	resp, body := doJSON(t, httpsClient, "GET", httpsBase+"/api/auth/me", nil,
		map[string]string{"Cookie": HTTP_SESSION_COOKIE + "=" + httpToken})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"alice"`) {
		t.Fatalf("https did not read http session: %d %s", resp.StatusCode, body)
	}
	resp, body = doJSON(t, httpClient, "GET", httpBase+"/api/auth/me", nil,
		map[string]string{"Cookie": SESSION_COOKIE + "=" + secureToken})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"alice"`) {
		t.Fatalf("http did not read https session: %d %s", resp.StatusCode, body)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not stop after cancel")
	}
}

func TestServeRejectsInvalidCertificate(t *testing.T) {
	dir := t.TempDir()
	cert := filepath.Join(dir, "bad.crt")
	key := filepath.Join(dir, "bad.key")
	_ = os.WriteFile(cert, []byte("not a cert"), 0o644)
	_ = os.WriteFile(key, []byte("not a key"), 0o644)
	srv := New(Deps{Users: NewMemoryUserStore(), TrustedProxies: map[string]bool{}})
	err := srv.Serve(context.Background(), ListenerPlan{
		Host: "127.0.0.1", HTTPPort: freePort(t), TLSPort: freePort(t), CertFile: cert, KeyFile: key,
	})
	if err == nil || !strings.Contains(err.Error(), "HTTPS 证书或私钥无效") {
		t.Fatalf("invalid cert error: %v", err)
	}
}

func TestSingleTLSListenerServesHTTPSOnMainPort(t *testing.T) {
	cert, key := writeSelfSignedCert(t)
	port := freePort(t)
	store := NewMemoryUserStore()
	if _, err := store.UpsertUser("admin", "admin", "admin"); err != nil {
		t.Fatal(err)
	}
	srv := New(Deps{Users: store, WebDir: writeTestWeb(t), DataDir: t.TempDir(),
		TrustedProxies: map[string]bool{}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ctx, ListenerPlan{Host: "127.0.0.1", HTTPPort: port, CertFile: cert, KeyFile: key})
	}()
	base := "https://127.0.0.1:" + itoa(port)
	waitHealthy(t, base+"/health", &tls.Config{InsecureSkipVerify: true})                                      //nolint:gosec // test cert
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec
	resp, _ := doJSON(t, client, "POST", base+"/api/auth/login", map[string]string{"username": "admin", "password": "admin"}, nil)
	if resp.StatusCode != 200 || !strings.Contains(cookieNamed(resp, SESSION_COOKIE), "Secure") {
		t.Fatalf("direct TLS login: %d %v", resp.StatusCode, setCookieHeaders(resp))
	}
	cancel()
	<-done
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	digits := []byte{}
	for value > 0 {
		digits = append([]byte{byte('0' + value%10)}, digits...)
		value /= 10
	}
	return string(digits)
}
