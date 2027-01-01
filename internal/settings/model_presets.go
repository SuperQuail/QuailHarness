package settings

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

// BuiltinPresets returns independent, inactive templates in desktop protocol
// names. Endpoints left blank by App require a deployment-specific base URL.
func BuiltinPresets() []Provider {
	templates := app.BuiltinProviders()
	out := make([]Provider, 0, len(templates))
	for _, p := range templates {
		protocol := p.Protocol
		if protocol == "openai-compatible" {
			protocol = ProtocolCompatible
		}
		template := Provider{
			ID: p.ID, Name: p.Name, URL: p.Endpoint, Protocol: protocol, Preset: p.Preset, Models: []Model{},
		}
		d := p.Adapter().Descriptor()
		template.Auth, template.After, template.ChatOnly = d.Auth, d.After, d.ChatOnly
		template.LoginLabel, template.LoginHint = d.LoginLabel, d.LoginHint
		out = append(out, template)
	}
	return out
}

// modelProvider validates the connection before looking up a key. Neither a
// display name nor a connection ID grants the semantics of a preset.
func modelProvider(protocol, endpoint, preset string) (app.Provider, error) {
	wire, err := coreProtocol(protocol)
	if err != nil {
		return app.Provider{}, err
	}
	base, err := normalizeEndpoint(endpoint)
	if err != nil {
		return app.Provider{}, err
	}
	if preset != "" {
		template, err := app.BuiltinProvider(preset)
		if template.Adapter().Descriptor().Auth != "" && base != template.Endpoint {
			return app.Provider{}, fmt.Errorf("%w: %w", core.ErrInvalid, ErrEndpoint)
		}
		if err != nil || template.Protocol != wire {
			return app.Provider{}, fmt.Errorf("%w: %w", core.ErrInvalid, ErrProtocolUnsupported)
		}
	}
	return app.Provider{Protocol: wire, Endpoint: base, Preset: preset}, nil
}

// Keep the original base for credential binding. Only the wire URL gets the
// Ollama API suffix, including when running behind a reverse proxy.
func modelBase(protocol, endpoint string) string {
	if protocol != "ollama" {
		return endpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return endpoint
	}
	u.Path = strings.TrimRight(u.Path, "/")
	switch {
	case strings.HasSuffix(u.Path, "/api/chat"):
		u.Path = strings.TrimSuffix(u.Path, "/chat")
	case strings.HasSuffix(u.Path, "/api/tags"):
		u.Path = strings.TrimSuffix(u.Path, "/tags")
	case !strings.HasSuffix(u.Path, "/api"):
		u.Path += "/api"
	}
	return u.String()
}
