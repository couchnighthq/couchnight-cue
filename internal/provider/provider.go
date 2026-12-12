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
	"regexp"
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
	// ErrKeyRefused: the provider refused the API key (401), or asked for one.
	ErrKeyRefused = errors.New("API key refused")
	// ErrNoTools: the provider says this model cannot call tools.
	ErrNoTools = errors.New("model cannot call tools")
	// ErrUnsupportedProvider: no adapter is registered for the provider name.
	ErrUnsupportedProvider = errors.New("provider not supported")
	// ErrBadAddress: the address is not an absolute http or https URL.
	ErrBadAddress = errors.New("address is not an http or https URL")
	// ErrKeyMissing: the provider type needs an API key and none is set. The
	// adapter sends no request that would need one.
	ErrKeyMissing = errors.New("API key missing")
	// ErrNoAccess: the provider answered 403, the key has no access.
	ErrNoAccess = errors.New("provider denied access")
	// ErrPayment: the provider answered 402, the account must pay first.
	ErrPayment = errors.New("provider requires payment")
	// ErrRateLimited: the provider answered 429, too many requests.
	ErrRateLimited = errors.New("provider is rate limiting")
	// ErrRedirected: the provider answered with a redirect, which Cue does
	// not follow (see NoRedirect).
	ErrRedirected = errors.New("provider redirected the request")
	// ErrKeyNeedsHTTPS: a cloud adapter has a key but the address is plain
	// http. Cue sends a cloud key only over https.
	ErrKeyNeedsHTTPS = errors.New("API key needs an https address")
)

// IsCloud reports whether provider type t is a cloud provider: every type
// except "ollama". "custom" counts as cloud because Cue cannot see where the
// address points.
func IsCloud(t string) bool { return settings.IsCloud(t) }

// KeyRequired reports whether provider type t cannot work without an API
// key: the types Silo marks KeyRequired (openai, openrouter, groq, gemini)
// and anthropic. "custom" and "ollama" work with or without one.
func KeyRequired(t string) bool {
	switch t {
	case "openai", "openrouter", "groq", "gemini", "anthropic":
		return true
	}
	return false
}

// StatusError maps a provider's HTTP status to one of the errors above, or
// nil for a status it has no special word for. Callers word these errors
// themselves and never show the provider's own text, which can echo the key.
func StatusError(status int) error {
	switch {
	case status == http.StatusUnauthorized:
		return ErrKeyRefused
	case status == http.StatusPaymentRequired:
		return ErrPayment
	case status == http.StatusForbidden:
		return ErrNoAccess
	case status == http.StatusTooManyRequests:
		return ErrRateLimited
	case status >= 300 && status < 400:
		return ErrRedirected
	}
	return nil
}

// NoRedirect returns a copy of client (nil: a new client) that follows no
// redirect: a redirect ends the request with ErrRedirected. Go drops the
// Authorization header when a redirect leads to another host, but it keeps
// custom headers such as x-api-key and x-goog-api-key, so following one
// could hand the key to another host. Cloud adapters send every request
// through such a copy.
func NoRedirect(client *http.Client) *http.Client {
	c := &http.Client{}
	if client != nil {
		*c = *client
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return ErrRedirected }
	return c
}

// apiVersionSegment matches a path segment that names an API version, such
// as v1, v2 or v1beta.
var apiVersionSegment = regexp.MustCompile(`^v[0-9]+(?:(?:alpha|beta)[0-9]*)?$`)

// HasAPIVersion reports whether u's path already names an API version, as
// in https://host/v1 or https://host/v1beta/openai. It is the rule Silo uses
// to decide whether to add /v1 to an address (silo-server
// internal/ai/llm/client.go, HasAPIVersion).
func HasAPIVersion(u *url.URL) bool {
	for _, segment := range strings.Split(u.Path, "/") {
		if apiVersionSegment.MatchString(segment) {
			return true
		}
	}
	return false
}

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
