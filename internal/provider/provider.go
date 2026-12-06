// Package provider is the one layer through which Cue talks to a model
// provider (a server that runs language models, such as Ollama).
//
// Each provider has an adapter: a small type that lists the provider's
// models, checks that the provider answers, and sends it one chat request.
// Each adapter lives in its own subpackage (internal/provider/ollama) and
// registers itself here by name from an init function. A new provider adds a
// subpackage, one Register call in it, and one blank import where the
// adapters are loaded (internal/check); nothing else changes.
//
// Adapters live in subpackages and register themselves, rather than being
// picked by a switch in New, because a subpackage imports this package for
// its types and Go forbids the import going both ways.
package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"

	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// Errors an adapter returns. Callers match them with errors.Is and turn them
// into their own wording; an adapter's wrapped detail is never shown to the
// owner, because provider text can echo the API key.
var (
	// ErrUnreachable: nothing answered at the address.
	ErrUnreachable = errors.New("provider unreachable")
	// ErrNotProvider: something answered, but it is not this kind of provider.
	ErrNotProvider = errors.New("address is not this provider")
	// ErrKeyRefused: the provider refused the API key, or asked for one.
	ErrKeyRefused = errors.New("API key refused")
	// ErrNoTools: the provider says this model cannot call tools.
	ErrNoTools = errors.New("model cannot call tools")
	// ErrUnsupportedProvider: no adapter is registered for the provider name.
	ErrUnsupportedProvider = errors.New("provider not supported")
	// ErrBadAddress: the address is not an absolute http or https URL.
	ErrBadAddress = errors.New("address is not an http or https URL")
)

// Model is one model the provider offers.
type Model struct{ ID string }

// Tool is a function the model may call. Parameters is a JSON Schema object.
type Tool struct {
	Name        string
	Description string
	Parameters  map[string]any
}

// Message is one turn of a chat: Role is "system", "user" or "assistant".
type Message struct{ Role, Content string }

// ChatRequest is one chat call: the model, the conversation so far and the
// tools the model may call.
type ChatRequest struct {
	Model    string
	Messages []Message
	Tools    []Tool
}

// ChatResponse is the model's answer: text, tool calls, or both.
type ChatResponse struct {
	Content   string
	ToolCalls []ToolCall
}

// ToolCall is one call the model asked for, with its decoded arguments.
type ToolCall struct {
	Name      string
	Arguments map[string]any
}

// Adapter is what every provider offers Cue.
type Adapter interface {
	// CheckConnection confirms that the provider answers at the address.
	CheckConnection(ctx context.Context) error
	// ListModels returns the provider's models.
	ListModels(ctx context.Context) ([]Model, error)
	// Chat sends one chat request and waits for the whole answer.
	Chat(ctx context.Context, req ChatRequest) (ChatResponse, error)
}

// Factory builds an adapter for a validated base URL and API key. client is
// the HTTP client the adapter uses for every request.
type Factory func(baseURL *url.URL, apiKey string, client *http.Client) Adapter

// registered holds one adapter factory and the name owners see.
type registered struct {
	displayName string
	factory     Factory
}

var (
	mu       sync.RWMutex
	adapters = map[string]registered{}
)

// Register adds an adapter under its provider type name, such as "ollama".
// displayName is the name the owner sees in messages, such as "Ollama".
// Adapter subpackages call it from init.
func Register(name, displayName string, f Factory) {
	mu.Lock()
	defer mu.Unlock()
	adapters[name] = registered{displayName: displayName, factory: f}
}

// Names returns the registered provider type names, sorted.
func Names() []string {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]string, 0, len(adapters))
	for n := range adapters {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// DisplayName returns the owner-facing name of a provider, or the type name
// itself when no adapter is registered under it.
func DisplayName(name string) string {
	mu.RLock()
	defer mu.RUnlock()
	if r, ok := adapters[name]; ok {
		return r.displayName
	}
	return name
}

// New builds the adapter for s.Provider. It returns ErrUnsupportedProvider
// when no adapter has that name, and ErrBadAddress when s.Address is not an
// absolute http or https URL. client nil means http.DefaultClient.
func New(s settings.Settings, client *http.Client) (Adapter, error) {
	mu.RLock()
	r, ok := adapters[s.Provider]
	mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedProvider, s.Provider)
	}
	base, err := ParseAddress(s.Address)
	if err != nil {
		return nil, err
	}
	if client == nil {
		client = http.DefaultClient
	}
	return r.factory(base, s.APIKey, client), nil
}

// ParseAddress checks that address is an absolute http or https URL with a
// host, and returns it without a trailing slash.
func ParseAddress(address string) (*url.URL, error) {
	address = strings.TrimSpace(address)
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, ErrBadAddress
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery, u.Fragment = "", ""
	return u, nil
}
