package sites

import (
	"reflect"
	"testing"

	"javsp-go/internal/provider"
)

func TestRegisterAllRegistersP2Sites(t *testing.T) {
	registry := provider.NewRegistry()
	if err := RegisterAll(registry); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	wantNames := []string{"fanza", "fc2", "prestige"}
	if got := registry.Names(); !reflect.DeepEqual(got, wantNames) {
		t.Fatalf("Names() = %v, want %v", got, wantNames)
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
	if err := RegisterAll(nil); err == nil {
		t.Fatal("nil registry must fail")
	}
}
