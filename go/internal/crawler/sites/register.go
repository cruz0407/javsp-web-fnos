package sites

import (
	"errors"

	"javsp-go/internal/provider"
)

// RegisterAll explicitly registers the P2 cookie/API providers. Registration
// stays explicit (no init side effects) to match crawlerconfig's manifest and
// plan section 1/4.3.
func RegisterAll(registry *provider.Registry) error {
	if registry == nil {
		return errors.New("provider registry is nil")
	}
	return provider.RegisterAll(registry,
		provider.NamedFactory{
			Name: "fanza",
			Factory: func(deps provider.Deps) (provider.Provider, error) {
				return NewFanza(deps), nil
			},
		},
		provider.NamedFactory{
			Name: "fc2",
			Factory: func(deps provider.Deps) (provider.Provider, error) {
				return NewFC2(deps), nil
			},
		},
		provider.NamedFactory{
			Name: "prestige",
			Factory: func(deps provider.Deps) (provider.Provider, error) {
				return NewPrestige(deps), nil
			},
		},
	)
}
