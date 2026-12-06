// Package openaicompat is Cue's adapter for services that speak OpenAI's
// chat API: OpenAI, OpenRouter, Groq, Gemini (through its OpenAI-compatible
// address, as Silo does) and "custom", any other OpenAI-compatible service
// such as LM Studio. It uses OpenAI's official Go library.
//
// Addresses follow Silo's rule: Cue adds /v1 to an address whose path names
// no API version, so https://api.openai.com becomes https://api.openai.com/v1
// and https://openrouter.ai/api/v1 stays as typed. Gemini's chat goes to the
// address plus /v1beta/openai, and its models come from Gemini's own list,
// GET /v1beta/models, as Silo lists them.
//
// The adapter never follows a redirect and never retries: a redirect could
// carry the key to another host, and a retry could run past Silo's time
// limits. It sends a key only over https, which the library also insists on.
package openaicompat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/shared"

	"github.com/couchnighthq/couchnight-cue/internal/provider"
)

// Types lists the provider type names this adapter serves, with the names
// owners see.
var Types = map[string]string{
	"openai":     "OpenAI",
	"openrouter": "OpenRouter",
	"groq":       "Groq",
	"gemini":     "Google Gemini",
	"custom":     "OpenAI-compatible service",
}

func init() {
	for name, display := range Types {
		provider.Register(name, display, func(base *url.URL, apiKey string, client *http.Client) provider.Adapter {
			return New(name, base, apiKey, client)
		})
	}
}

// maxBody caps how much of a hand-read answer Cue reads.
const maxBody = 8 << 20

// Adapter talks to one OpenAI-compatible service.
type Adapter struct {
	kind   string
	chat   *url.URL // base of chat/completions and, except for Gemini, models
	root   *url.URL // the address with any version path cut off
	apiKey string
	client *http.Client
}

// New builds the adapter for provider type kind at address base.
func New(kind string, base *url.URL, apiKey string, client *http.Client) *Adapter {
	a := &Adapter{kind: kind, apiKey: apiKey, client: provider.NoRedirect(client)}
	a.root = beforeVersion(base)
	switch {
	case kind == "gemini":
		a.chat = join(a.root, "/v1beta/openai")
	case provider.HasAPIVersion(base):
		a.chat = base
	default:
		a.chat = join(base, "/v1")
	}
	return a
}

// beforeVersion returns u with its path cut before the first API version
// segment, or u itself when the path names none.
func beforeVersion(u *url.URL) *url.URL {
	out := *u
	parts := strings.Split(u.Path, "/")
	for i, p := range parts {
		if provider.HasAPIVersion(&url.URL{Path: p}) {
			out.Path = strings.Join(parts[:i], "/")
			break
		}
	}
	return &out
}

func join(u *url.URL, path string) *url.URL {
	out := *u
	out.Path = strings.TrimRight(u.Path, "/") + path
	return &out
}

// ready returns why no keyed request may be sent, or nil.
func (a *Adapter) ready() error {
	if a.apiKey == "" && provider.KeyRequired(a.kind) {
		return provider.ErrKeyMissing
	}
	if a.apiKey != "" && a.chat.Scheme != "https" {
		return provider.ErrKeyNeedsHTTPS
	}
	return nil
}

// options are the library options for every call. The library's own
// defaults read OPENAI_* environment variables; the services below are
// built without them, so only the saved address and key are used.
func (a *Adapter) options() []option.RequestOption {
	opts := []option.RequestOption{
		option.WithBaseURL(a.chat.String() + "/"),
		option.WithHTTPClient(a.client),
		option.WithMaxRetries(0),
	}
	if a.apiKey != "" {
		opts = append(opts, option.WithAPIKey(a.apiKey))
	}
	return opts
}

// CheckConnection asks for the model list without the key. Any HTTP answer
// counts as reachable; the key is checked by ListModels.
func (a *Adapter) CheckConnection(ctx context.Context) error {
	u := join(a.chat, "/models")
	if a.kind == "gemini" {
		u = join(a.root, "/v1beta/models")
	}
	_, _, err := a.get(ctx, u, false)
	if errors.Is(err, provider.ErrRedirected) {
		return nil
	}
	return err
}

// ListModels returns the service's models. A service that answers 404 or
// 405 lists no models and gives an empty list.
func (a *Adapter) ListModels(ctx context.Context) ([]provider.Model, error) {
	if err := a.ready(); err != nil {
		return nil, err
	}
	if a.kind == "gemini" {
		return a.geminiModels(ctx)
	}
	svc := openai.NewModelService(a.options()...)
	page, err := svc.List(ctx)
	if err != nil {
		if status(err) == http.StatusNotFound || status(err) == http.StatusMethodNotAllowed {
			return []provider.Model{}, nil
		}
		return nil, wrap(ctx, err)
	}
	out := []provider.Model{}
	for _, m := range page.Data {
		if m.ID != "" {
			out = append(out, provider.Model{ID: m.ID})
		}
	}
	return out, nil
}

// geminiModels reads Gemini's own model list, keeps the models that can
// generate text (generateContent) and drops the "models/" prefix, as Silo
// does (silo-server internal/ai/llm/models.go).
func (a *Adapter) geminiModels(ctx context.Context) ([]provider.Model, error) {
	st, body, err := a.get(ctx, join(a.root, "/v1beta/models"), true)
	if err != nil {
		return nil, err
	}
	if e := provider.StatusError(st); e != nil {
		return nil, e
	}
	if st == http.StatusNotFound || st == http.StatusMethodNotAllowed {
		return []provider.Model{}, nil
	}
	if st != http.StatusOK {
		return nil, fmt.Errorf("%w: gemini model list answered %d", provider.ErrNotProvider, st)
	}
	var list struct {
		Models []struct {
			Name    string   `json:"name"`
			Methods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("%w: gemini model list is not JSON", provider.ErrNotProvider)
	}
	out := []provider.Model{}
	for _, m := range list.Models {
		if id := strings.TrimPrefix(m.Name, "models/"); id != "" && slices.Contains(m.Methods, "generateContent") {
			out = append(out, provider.Model{ID: id})
		}
	}
	return out, nil
}

// get sends a GET, with the key (Gemini's x-goog-api-key header) when
// withKey is true. A redirect returns ErrRedirected.
func (a *Adapter) get(ctx context.Context, u *url.URL, withKey bool) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: build request", provider.ErrUnreachable)
	}
	req.Header.Set("Accept", "application/json")
	if withKey && a.apiKey != "" {
		req.Header.Set("X-Goog-Api-Key", a.apiKey)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return 0, nil, transportError(ctx, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return 0, nil, transportError(ctx, err)
	}
	return resp.StatusCode, data, nil
}

// Chat sends one chat request and returns the answer's text and tool calls.
func (a *Adapter) Chat(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	if err := a.ready(); err != nil {
		return provider.ChatResponse{}, err
	}
	params := openai.ChatCompletionNewParams{Model: req.Model}
	for _, m := range req.Messages {
		switch m.Role {
		case "system":
			params.Messages = append(params.Messages, openai.SystemMessage(m.Content))
		case "assistant":
			params.Messages = append(params.Messages, openai.AssistantMessage(m.Content))
		default:
			params.Messages = append(params.Messages, openai.UserMessage(m.Content))
		}
	}
	for _, t := range req.Tools {
		fn := shared.FunctionDefinitionParam{Name: t.Name, Parameters: shared.FunctionParameters(t.Parameters)}
		if t.Description != "" {
			fn.Description = openai.String(t.Description)
		}
		params.Tools = append(params.Tools, openai.ChatCompletionFunctionTool(fn))
	}
	svc := openai.NewChatCompletionService(a.options()...)
	out, err := svc.New(ctx, params)
	if err != nil {
		return provider.ChatResponse{}, wrap(ctx, err)
	}
	var resp provider.ChatResponse
	if len(out.Choices) == 0 {
		return resp, nil
	}
	msg := out.Choices[0].Message
	resp.Content = msg.Content
	for _, c := range msg.ToolCalls {
		if c.Function.Name == "" {
			continue
		}
		args := map[string]any{}
		if strings.TrimSpace(c.Function.Arguments) != "" {
			if err := json.Unmarshal([]byte(c.Function.Arguments), &args); err != nil {
				return provider.ChatResponse{}, fmt.Errorf("%w: tool arguments are not JSON", provider.ErrNotProvider)
			}
		}
		resp.ToolCalls = append(resp.ToolCalls, provider.ToolCall{Name: c.Function.Name, Arguments: args})
	}
	return resp, nil
}

// status returns the HTTP status of a library error, or 0.
func status(err error) int {
	var apiErr *openai.Error
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode
	}
	return 0
}

// wrap turns a library error into one of provider's errors. It never keeps
// the library's text, which holds the provider's answer.
func wrap(ctx context.Context, err error) error {
	if st := status(err); st != 0 {
		if e := provider.StatusError(st); e != nil {
			return e
		}
		return fmt.Errorf("%w: answered %d", provider.ErrNotProvider, st)
	}
	return transportError(ctx, err)
}

// transportError is ctx's error when ctx has ended, ErrRedirected for a
// refused redirect, and ErrUnreachable otherwise.
func transportError(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, provider.ErrRedirected):
		return provider.ErrRedirected
	default:
		return provider.ErrUnreachable
	}
}
