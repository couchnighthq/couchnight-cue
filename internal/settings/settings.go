// Package settings reads Cue's settings from the entries Silo sends.
//
// The owner fills Cue's settings in on Silo's plugin settings form. Silo
// stores them as two global config entries and sends both to Cue each time
// the plugin starts (Runtime.Configure) and each time the owner presses
// Test connection (with the unsaved values):
//
//   - "settings": provider, address, api_key, cloud_private, chattiness.
//   - "model": the model id, kept in its own entry so that Cue's own model
//     page (a later change) can save it without writing the API key back.
//
// Parse never fails. A missing value, or one of the wrong type, takes the
// field's default, so a bad saved value can never stop Cue from starting.
package settings

import (
	"context"
	"strings"
	"sync"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
)

// EntryKey names the Silo config entry that holds every setting except the model.
const EntryKey = "settings"

// ModelEntryKey names the Silo config entry that holds only the model.
const ModelEntryKey = "model"

// Defaults for a fresh install with nothing saved.
const (
	DefaultProvider = "ollama"
	DefaultAddress  = "http://192.168.1.224:11434"
	DefaultModel    = "gemma4:26b"
)

// Chattiness is how much Cue says in its replies.
type Chattiness string

// The three chattiness levels the owner can pick. Brief means one short line
// per card and a one-sentence reply.
const (
	ChattinessBrief  Chattiness = "brief"
	ChattinessNormal Chattiness = "normal"
	ChattinessChatty Chattiness = "chatty"
)

// Settings is Cue's parsed configuration.
type Settings struct {
	// Provider is the model provider's type name, the same name Silo's own AI
	// settings use: "ollama", "openai", "openrouter", "groq", "gemini",
	// "custom" (any OpenAI-compatible service), or "anthropic", which Silo's
	// AI settings lack. Another name is kept as typed so the configuration
	// check can say it is not supported.
	Provider string
	// Address is the provider's base URL. It is kept as typed, even when blank
	// or malformed, so the configuration check can name the problem.
	Address string
	// APIKey is sent only to Address, and only when it is not empty.
	APIKey string
	// Model is the model id Cue asks the provider to run.
	Model string
	// CloudPrivate limits what Cue sends a cloud provider (see IsCloud): the
	// ask, the earlier asks of the conversation and the candidates' title
	// details, and never the profile's memory or its viewing history.
	CloudPrivate bool
	// Chattiness is how much Cue says. A later change makes replies follow it.
	Chattiness Chattiness
}

// IsCloud reports whether provider type t sends Cue's requests off the home
// network. Every type except "ollama" counts as cloud, "custom" included,
// because Cue cannot see where a custom address points.
func IsCloud(t string) bool { return t != DefaultProvider }

// PrivateCloud reports whether Cue must hold back the profile's memory and
// viewing history from the model: a cloud provider with CloudPrivate on.
func (s Settings) PrivateCloud() bool { return IsCloud(s.Provider) && s.CloudPrivate }

// Defaults returns the settings of a fresh install.
func Defaults() Settings {
	return Settings{
		Provider:     DefaultProvider,
		Address:      DefaultAddress,
		Model:        DefaultModel,
		CloudPrivate: true,
		Chattiness:   ChattinessNormal,
	}
}

// Parse reads the settings from Silo's config entries. It never fails:
// absent, unknown or wrong-type values take the field's default.
func Parse(entries []*pluginv1.ConfigEntry) Settings {
	main, model := split(entries)
	return parseMaps(main, model)
}

// split returns the "settings" and "model" entries as plain maps, or nil for
// an entry Silo did not send.
func split(entries []*pluginv1.ConfigEntry) (main, model map[string]any) {
	for _, e := range entries {
		if e == nil {
			continue
		}
		switch e.GetKey() {
		case EntryKey:
			main = e.GetValue().AsMap()
		case ModelEntryKey:
			model = e.GetValue().AsMap()
		}
	}
	return main, model
}

func parseMaps(main, model map[string]any) Settings {
	s := Defaults()
	if v, ok := main["provider"].(string); ok && strings.TrimSpace(v) != "" {
		s.Provider = strings.TrimSpace(v)
	}
	if v, ok := main["address"].(string); ok {
		s.Address = strings.TrimSpace(v)
	}
	if v, ok := main["api_key"].(string); ok {
		s.APIKey = strings.TrimSpace(v)
	}
	if v, ok := main["cloud_private"].(bool); ok {
		s.CloudPrivate = v
	}
	if v, ok := main["chattiness"].(string); ok {
		switch c := Chattiness(v); c {
		case ChattinessBrief, ChattinessNormal, ChattinessChatty:
			s.Chattiness = c
		}
	}
	if v, ok := model["model"].(string); ok && strings.TrimSpace(v) != "" {
		s.Model = strings.TrimSpace(v)
	}
	return s
}

// Holder keeps the running settings. Silo's Runtime.Configure call fills it
// through Configure; Cue's routes read it. It also keeps the "model" entry
// exactly as Silo sent it, so the model page can write that entry back with
// only the model changed. It is safe for concurrent use.
type Holder struct {
	mu       sync.RWMutex
	settings Settings
	model    map[string]any // the "model" entry as Silo sent it; nil when none
	loaded   bool
}

// Configure stores the entries Silo sent. It always returns nil, because a
// returned error would stop Cue from starting.
func (h *Holder) Configure(_ context.Context, entries []*pluginv1.ConfigEntry) error {
	main, model := split(entries)
	s := parseMaps(main, model)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.settings = s
	h.model = model
	h.loaded = true
	return nil
}

// Settings returns the running settings. Before Silo calls Configure it
// returns the defaults.
func (h *Holder) Settings() Settings {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if !h.loaded {
		return Defaults()
	}
	return h.settings
}

// Key names the Silo config entry that Entry returns and SetModel changes.
func (h *Holder) Key() string { return ModelEntryKey }

// Entry returns a copy of the "model" entry as Silo sent it, or nil when Silo
// sent none.
func (h *Holder) Entry() map[string]any {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.model == nil {
		return nil
	}
	out := make(map[string]any, len(h.model))
	for k, v := range h.model {
		out[k] = v
	}
	return out
}

// Model returns the running model id.
func (h *Holder) Model() string { return h.Settings().Model }

// SetModel changes the running model: Model(), Settings().Model and the
// "model" field of Entry(). With no entry yet, Entry() becomes {"model": model}.
func (h *Holder) SetModel(model string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.loaded {
		h.settings = Defaults()
		h.loaded = true
	}
	h.settings.Model = model
	next := make(map[string]any, len(h.model)+1)
	for k, v := range h.model {
		next[k] = v
	}
	next["model"] = model
	h.model = next
}
