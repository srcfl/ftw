package evcloud

import (
	"fmt"

	"github.com/srcfl/ftw/go/internal/config"
)

// Charger is the common representation returned by all providers.
type Charger struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// Provider can authenticate (if required) with an EV charger service
// and list the chargers reachable via the supplied EVCharger config.
type Provider interface {
	// NeedsAuth reports whether ListChargers needs a password.
	NeedsAuth() bool
	ListChargers(*config.EVCharger) ([]Charger, error)
}

var providers = map[string]Provider{}

// Register adds a named provider. Call from init().
//
// Panics on nil or duplicate registration — both indicate a programming
// error (two packages claiming the same provider string would otherwise
// race on init-order and silently pick the last one).
func Register(name string, p Provider) {
	if p == nil {
		panic(fmt.Sprintf("evcloud: Register(%q): nil provider", name))
	}
	if _, exists := providers[name]; exists {
		panic(fmt.Sprintf("evcloud: Register(%q): provider already registered", name))
	}
	providers[name] = p
}

// Get returns the provider for the given name or an error.
func Get(name string) (Provider, error) {
	p, ok := providers[name]
	if !ok {
		return nil, fmt.Errorf("unknown ev provider: %q", name)
	}
	return p, nil
}

// Names returns all registered provider names in arbitrary order.
func Names() []string {
	out := make([]string, 0, len(providers))
	for k := range providers {
		out = append(out, k)
	}
	return out
}
