// Package capability defines the extensible capability registry shared across
// Phase 1 tools and Phase 2-4 remote desktop, file transfer, SSH, browser, and computer use modules.
package capability

import (
	"maps"
	"slices"
)

type Health struct {
	Name      string         `json:"name"`
	Phase     int            `json:"phase"`
	Enabled   bool           `json:"enabled"`
	Available bool           `json:"available"`
	Detail    string         `json:"detail,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

type Provider interface {
	Name() string
	Phase() int
	Health() Health
}

type Registry struct {
	providers map[string]Provider
}

func NewRegistry() *Registry {
	return &Registry{providers: map[string]Provider{}}
}

func (r *Registry) Register(p Provider) {
	if p == nil || p.Name() == "" {
		return
	}
	r.providers[p.Name()] = p
}

func (r *Registry) Report() []Health {
	names := slices.Sorted(maps.Keys(r.providers))
	out := make([]Health, 0, len(names))
	for _, name := range names {
		out = append(out, r.providers[name].Health())
	}
	return out
}

type StaticProvider struct {
	health Health
}

func NewStaticProvider(h Health) StaticProvider { return StaticProvider{health: h} }
func (p StaticProvider) Name() string          { return p.health.Name }
func (p StaticProvider) Phase() int            { return p.health.Phase }
func (p StaticProvider) Health() Health        { return p.health }
