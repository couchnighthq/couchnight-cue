// Package provider is the one layer through which Cue talks to a model
// provider (a server that runs language models, such as Ollama).
//
// Each provider has an adapter: a small type that lists the provider's
// models, checks that the provider answers, and sends it one chat request.
// Each adapter lives in its own subpackage (internal/provider/ollama) and
// registers itself here by name from an init function. A new provider adds a
// subpackage, one Register call in it, and one blank import in
// internal/provider/adapters; nothing else changes. Every package that calls
// New imports internal/provider/adapters.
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
	"slices"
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

// ChatModelIDs returns the ids of the chat models in ms: trimmed, without
// blanks and without models that are not chat models, sorted and without
// repeats. It never returns nil. Cue's model list route and the
// configuration check's "model not found" message both use it.
func ChatModelIDs(ms []Model) []string {
	ids := make([]string, 0, len(ms))
	for _, m := range ms {
		id := strings.TrimSpace(m.ID)
		if id != "" && isChatModel(id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// isChatModel reports whether a model id names a chat model, by the name
// rule Silo uses for providers whose list does not say (silo-server
// internal/ai/llm/models.go:147-165). Embedding, speech, image and safety
// models are not chat models.
func isChatModel(id string) bool {
	name := strings.ToLower(id)
	for _, part := range []string{
		"embed", "minilm", "bge-", "e5-", "nomic", // embedding models
		"whisper", "transcribe", // speech to text
		"tts", "dall-e", "image", "moderation", "realtime", "sora", "audio", "rerank", "guard", // other kinds
	} {
		if strings.Contains(name, part) {
			return false
		}
	}
	return true
}

// Tool is a function the model may call. Parameters is a JSON Schema object.
type Tool struct {
	Name        string
	Description string
	Parameters  map[string]any
}

// Message is one turn of a chat: Role is "system", "user" or "assistant".
type Message struct{ Role, Content string }

// Format asks for a structured answer: the answer's text is one JSON value
// that follows Schema. Name says what the answer is, such as "understand";
// providers that want a name for the schema use it.
type Format struct {
	Name   string
	Schema map[string]any
}

// ChatRequest is one chat call: the model, the conversation so far, and
// either the tools the model may call or the format of its answer.
type ChatRequest struct {
	Model    string
	Messages []Message
	Tools    []Tool
	// Format, when set, asks the provider to hold the answer's text to
	// Format.Schema (Ollama's "format", a JSON-schema response format
	// elsewhere). An adapter whose provider cannot do that sends the request
	// without it; the caller checks the answer either way.
	Format *Format
	// Think lets a model that can reason before it answers do so. Cue
	// leaves it off: reasoning makes each call many seconds slower and
	// does not make Cue's short structured answers better. An adapter whose
	// provider has a switch for it turns reasoning off when Think is false.
	Think bool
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

// Loader is offered by adapters whose provider loads a model into memory on
// first use (Ollama only). Cue uses it to load the saved model in the
// background, so that a Test connection press does not have to wait for it.
type Loader interface {
	// Loaded reports whether the provider holds model in memory now. A name
	// without a tag, such as "gemma4", matches "gemma4:latest", as in the
	// configuration check's model check.
	Loaded(ctx context.Context, model string) (bool, error)
	// Load asks the provider to load model and waits until it has. The
	// provider's own keep-alive time then applies. Ending ctx before the load
	// ends makes Ollama abort the load.
	Load(ctx context.Context, model string) error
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
