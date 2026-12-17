package sites

import (
	"testing"

	"javsp-go/internal/provider"
)

// TestRegisterAllRegistersP2Sites verifies the P2 subset of the merged
// RegisterAll (P1 + P2, 16 sites; updated for the go-full merge, 191-W-int).
func TestRegisterAllRegistersP2Sites(t *testing.T) {
	registry := provider.NewRegistry()
	if err := RegisterAll(registry); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	wantNames := []string{"fanza", "fc2", "prestige"}
	if got := registry.Names(); len(got) != 16 {
		t.Fatalf("Names() = %v, want the 16 P1+P2 sites", got)
	}
	for _, name := range wantNames {
		if !registry.Has(name) {
			t.Fatalf("missing P2 provider %s", name)
		}
	}
	wantCopy := map[string]bool{"fanza": true, "fc2": false, "prestige": true}
	for _, name := range wantNames {
		built, err := registry.Get(name)
		if err != nil {
			t.Fatalf("Get(%s): %v", name, err)
		}
		parser, ok := built.(provider.MovieParser)
		if !ok {
			t.Fatalf("%s does not implement provider.MovieParser", name)
		}
		if parser.Name() != name {
			t.Fatalf("%s Name() = %q", name, parser.Name())
		}
		if parser.Site() != name {
			t.Fatalf("%s Site() = %q", name, parser.Site())
		}
		copySupport, ok := built.(provider.CopySupport)
		if !ok || copySupport.SupportsCopy() != wantCopy[name] {
			t.Fatalf("%s SupportsCopy = %v (ok=%v), want %v", name, ok && copySupport.SupportsCopy(), ok, wantCopy[name])
		}
	}
	if err := RegisterAll(registry); err == nil {
		t.Fatal("duplicate RegisterAll must fail")
	}
	// sites.RegisterAll(nil) is a documented no-op (register.go nil guard).
	if err := RegisterAll(nil); err != nil {
		t.Fatalf("nil registry must be a no-op, got %v", err)
	}
}