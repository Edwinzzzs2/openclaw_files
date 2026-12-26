package app

import (
	"encoding/json"
	"os"
	"strings"
)

// Only the primary model selected by explicit Weixin bindings is eligible.
// Never fall back to scanning other providers in the secondary configuration.
func readWeixinProvider(path string) (openClawProviderConfig, bool) {
	var zero openClawProviderConfig
	data, err := os.ReadFile(path)
	if err != nil {
		return zero, false
	}
	type agent struct {
		Model json.RawMessage
	}
	var config struct {
		Channels map[string]struct {
			Enabled *bool
		}
		Bindings []struct {
			AgentID string
			Match   struct{ Channel string }
		}
		Agents struct {
			Defaults agent
			Entries  map[string]agent
		}
		Models struct {
			Providers map[string]json.RawMessage
		}
	}
	if json.Unmarshal(data, &config) != nil {
		return zero, false
	}
	const channel = "openclaw-weixin"
	if enabled := config.Channels[channel].Enabled; enabled != nil && !*enabled {
		return zero, false
	}

	var selected string
	for _, binding := range config.Bindings {
		if binding.Match.Channel != channel || binding.AgentID == "" {
			continue
		}
		entry, ok := config.Agents.Entries[binding.AgentID]
		if !ok {
			return zero, false
		}
		model := entry.Model
		if len(model) == 0 {
			model = config.Agents.Defaults.Model
		}
		var primary string
		if json.Unmarshal(model, &primary) != nil {
			var spec struct{ Primary string }
			if json.Unmarshal(model, &spec) != nil {
				return zero, false
			}
			primary = spec.Primary
		}
		name, id, ok := strings.Cut(primary, "/")
		if !ok || name == "" || id == "" || (selected != "" && selected != name) {
			return zero, false
		}
		selected = name
	}
	var provider openClawProviderConfig
	if selected == "" || json.Unmarshal(config.Models.Providers[selected], &provider) != nil {
		return zero, false
	}
	provider.Name = "微信"
	provider.BaseURL = strings.TrimSpace(provider.BaseURL)
	provider.APIKey = strings.TrimSpace(provider.APIKey)
	if provider.BaseURL == "" || provider.APIKey == "" || strings.HasPrefix(provider.APIKey, "${") {
		return zero, false
	}
	return provider, true
}
