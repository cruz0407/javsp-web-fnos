package sites

import "javsp-go/internal/provider"

// P1Factories is the explicit registration list for the 13 P1 pure-static Go
// providers (no init() side effects; mirrors javinizer RegisterAll style).
func P1Factories() []provider.NamedFactory {
	return []provider.NamedFactory{
		{Name: "airavfix", Factory: newAiravfix},
		{Name: "arzon", Factory: newArzon},
		{Name: "arzon_iv", Factory: newArzonIV},
		{Name: "avsox", Factory: newAvsox},
		{Name: "avwiki", Factory: newAvwiki},
		{Name: "dl_getchu", Factory: newDlGetchu},
		{Name: "fc2fan", Factory: newFc2fan},
		{Name: "fc2ppvdb", Factory: newFc2ppvdb},
		{Name: "gyutto", Factory: newGyutto},
		{Name: "jav321fix", Factory: newJav321fix},
		{Name: "javmenu", Factory: newJavmenu},
		{Name: "mgstage", Factory: newMgstage},
		{Name: "njav", Factory: newNjav},
	}
}

// RegisterAll registers the 13 P1 providers explicitly on r.
func RegisterAll(r *provider.Registry) error {
	if r == nil {
		return nil
	}
	return r.RegisterAll(P1Factories()...)
}

// NewRegistry returns a registry with the 13 P1 providers registered (used by
// tests and crawl-one debug wiring).
func NewRegistry() (*provider.Registry, error) {
	r := provider.NewRegistry()
	if err := RegisterAll(r); err != nil {
		return nil, err
	}
	return r, nil
}
