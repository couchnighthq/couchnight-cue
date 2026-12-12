// Package settings reads Cue's settings from the entries Silo sends.
//
// The owner fills Cue's settings in on Silo's plugin settings form, in one
// panel. Silo stores them as one global config entry, "settings" (provider,
// address, api_key, model, cloud_private, chattiness), and sends it to Cue
// each time the plugin starts (Runtime.Configure) and each time the owner
// presses Test connection (with the unsaved values).
//
// An earlier version kept the model in an entry of its own, "model". Silo
// still sends that entry when it was saved; Cue ignores it, so the owner
// picks the model again once.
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

// EntryKey names the Silo config entry that holds every setting.
const EntryKey = "settings"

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
	// settings use. Only "ollama" works today. Another name is kept as typed
	// so the configuration check can say it is not supported yet.
	Provider string
	// Address is the provider's base URL. It is kept as typed, even when blank
	// or malformed, so the configuration check can name the problem.
	Address string
	// APIKey is sent only to Address, and only when it is not empty.
	APIKey string
	// Model is the model id Cue asks the provider to run.
	Model string
	// CloudPrivate asks cloud providers not to keep or train on Cue's
	// requests. A later change reads it.
	CloudPrivate bool
	// Chattiness is how much Cue says. A later change makes replies follow it.
	Chattiness Chattiness
}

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
	return parseMap(find(entries))
}

// find returns the "settings" entry as a plain map, or nil when Silo did not
// send it.
func find(entries []*pluginv1.ConfigEntry) map[string]any {
	for _, e := range entries {
		if e != nil && e.GetKey() == EntryKey {
			return e.GetValue().AsMap()
		}
	}
	return nil
}

func parseMap(main map[string]any) Settings {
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
	if v, ok := main["model"].(string); ok && strings.TrimSpace(v) != "" {
		s.Model = strings.TrimSpace(v)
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
	return s
}

// Holder keeps the running settings. Silo's Runtime.Configure call fills it
// through Configure; Cue's routes read it. It is safe for concurrent use.
type Holder struct {
	mu       sync.RWMutex
	settings Settings
	loaded   bool
}

// Configure stores the entries Silo sent. It always returns nil, because a
// returned error would stop Cue from starting.
func (h *Holder) Configure(_ context.Context, entries []*pluginv1.ConfigEntry) error {
	s := Parse(entries)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.settings = s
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

// Model returns the running model id.
func (h *Holder) Model() string { return h.Settings().Model }
