package httpsrv

import "testing"

func TestMissavProxyFreeMirrorIsValidated(t *testing.T) {
	config := loadVendorConfig(t)
	proxyFree := config.Map("network").Map("proxy_free")
	if got := proxyFree.String("missav"); got != "https://missav.live" {
		t.Fatalf("vendor proxy_free.missav = %q", got)
	}
	proxyFree.Set("missav", "https://missav.ws")
	if err := ValidateConfigData(config); err != nil {
		t.Fatalf("missav mirror rejected: %v", err)
	}
}
