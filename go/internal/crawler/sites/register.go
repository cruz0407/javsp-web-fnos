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

// P2Factories is the explicit registration list for the P2 cookie/API providers.
func P2Factories() []provider.NamedFactory {
	return []provider.NamedFactory{
		{Name: "fanza", Factory: func(deps provider.Deps) (provider.Provider, error) { return NewFanza(deps), nil }},
		{Name: "fc2", Factory: func(deps provider.Deps) (provider.Provider, error) { return NewFC2(deps), nil }},
		{Name: "prestige", Factory: func(deps provider.Deps) (provider.Provider, error) { return NewPrestige(deps), nil }},
	}
}

// RegisterAll explicitly registers the P1 + P2 providers (no init side effects),
// matching crawlerconfig's manifest and plan section 1/4.3.
func RegisterAll(r *provider.Registry) error {
	if r == nil {
		return nil
	}
	return r.RegisterAll(append(P1Factories(), P2Factories()...)...)
}

// NewRegistry returns a registry with the P1 + P2 providers registered (used by
// tests and crawl-one debug wiring).
func NewRegistry() (*provider.Registry, error) {
	r := provider.NewRegistry()
	if err := RegisterAll(r); err != nil {
		return nil, err
	}
	return r, nil
}