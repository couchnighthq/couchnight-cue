// Package anthropic is Cue's adapter for Anthropic's API, which Silo's own AI
// settings lack. It uses Anthropic's official Go library: GET /v1/models
// lists the models and POST /v1/messages runs one chat turn.
//
// The library adds v1/... to the address itself, so Cue trims one trailing
// /v1 from the address: https://api.anthropic.com/v1 works the same as
// https://api.anthropic.com. Like every cloud adapter it follows no
// redirect, never retries and sends the key only over https.
package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/couchnighthq/couchnight-cue/internal/provider"
)

// Name is the provider type name.
const Name = "anthropic"

// maxTokens bounds each answer. Cue's tool calls are short.
const maxTokens = 2048

// listLimit is how many models one list request asks for (the API's maximum).
const listLimit = 1000

func init() {
	provider.Register(Name, "Anthropic", func(base *url.URL, apiKey string, client *http.Client) provider.Adapter {
		return New(base, apiKey, client)
	})
}

// Adapter talks to Anthropic's API at one address.
type Adapter struct {
	base   *url.URL
	apiKey string
	client *http.Client
}

// New builds the adapter. base loses one trailing /v1.
func New(base *url.URL, apiKey string, client *http.Client) *Adapter {
	b := *base
	b.Path = strings.TrimSuffix(strings.TrimRight(b.Path, "/"), "/v1")
	return &Adapter{base: &b, apiKey: apiKey, client: provider.NoRedirect(client)}
}

func (a *Adapter) ready() error {
	if a.apiKey == "" {
		return provider.ErrKeyMissing
	}
	if a.base.Scheme != "https" {
		return provider.ErrKeyNeedsHTTPS
	}
	return nil
}

// options are the library options for every call. The services are built
// without the library's NewClient, which reads ANTHROPIC_* environment
// variables and credential files; WithoutEnvironmentDefaults keeps them out
// too if a later change builds a client. Only the saved address and key are
// used (TestCloudAdaptersIgnoreSDKEnvironment).
func (a *Adapter) options() []option.RequestOption {
	return []option.RequestOption{
		option.WithoutEnvironmentDefaults(),
		option.WithBaseURL(a.base.String() + "/"),
		option.WithHTTPClient(a.client),
		option.WithMaxRetries(0),
		option.WithAPIKey(a.apiKey),
	}
}

// CheckConnection asks for the model list without the key. Any HTTP answer
// counts as reachable; the key is checked by ListModels.
func (a *Adapter) CheckConnection(ctx context.Context) error {
	u := *a.base
	u.Path += "/v1/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return fmt.Errorf("%w: build request", provider.ErrUnreachable)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		if errors.Is(err, provider.ErrRedirected) && ctx.Err() == nil {
			return nil
		}
		return transportError(ctx, err)
	}
	resp.Body.Close()
	return nil
}

// ListModels returns Anthropic's models.
func (a *Adapter) ListModels(ctx context.Context) ([]provider.Model, error) {
	if err := a.ready(); err != nil {
		return nil, err
	}
	svc := sdk.NewModelService(a.options()...)
	page, err := svc.List(ctx, sdk.ModelListParams{Limit: sdk.Int(listLimit)})
	if err != nil {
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

// Chat sends one chat turn. System messages become Anthropic's system text.
func (a *Adapter) Chat(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	if err := a.ready(); err != nil {
		return provider.ChatResponse{}, err
	}
	params := sdk.MessageNewParams{Model: req.Model, MaxTokens: maxTokens}
	for _, m := range req.Messages {
		switch m.Role {
		case "system":
			params.System = append(params.System, sdk.TextBlockParam{Text: m.Content})
		case "assistant":
			params.Messages = append(params.Messages, sdk.NewAssistantMessage(sdk.NewTextBlock(m.Content)))
		default:
			params.Messages = append(params.Messages, sdk.NewUserMessage(sdk.NewTextBlock(m.Content)))
		}
	}
	for _, t := range req.Tools {
		schema := sdk.ToolInputSchemaParam{Properties: t.Parameters["properties"]}
		if req, ok := t.Parameters["required"].([]any); ok {
			for _, r := range req {
				if s, ok := r.(string); ok {
					schema.Required = append(schema.Required, s)
				}
			}
		} else if req, ok := t.Parameters["required"].([]string); ok {
			schema.Required = req
		}
		tool := sdk.ToolParam{Name: t.Name, InputSchema: schema}
		if t.Description != "" {
			tool.Description = sdk.String(t.Description)
		}
		params.Tools = append(params.Tools, sdk.ToolUnionParam{OfTool: &tool})
	}
	svc := sdk.NewMessageService(a.options()...)
	msg, err := svc.New(ctx, params)
	if err != nil {
		return provider.ChatResponse{}, wrap(ctx, err)
	}
	var resp provider.ChatResponse
	for _, block := range msg.Content {
		switch block.Type {
		case "text":
			resp.Content += block.Text
		case "tool_use":
			args := map[string]any{}
			if len(block.Input) > 0 {
				if err := json.Unmarshal(block.Input, &args); err != nil {
					return provider.ChatResponse{}, fmt.Errorf("%w: tool input is not JSON", provider.ErrNotProvider)
				}
			}
			resp.ToolCalls = append(resp.ToolCalls, provider.ToolCall{Name: block.Name, Arguments: args})
		}
	}
	return resp, nil
}

// wrap turns a library error into one of provider's errors, never keeping
// the library's text, which holds the provider's answer.
func wrap(ctx context.Context, err error) error {
	var apiErr *sdk.Error
	if errors.As(err, &apiErr) {
		if e := provider.StatusError(apiErr.StatusCode); e != nil {
			return e
		}
		return fmt.Errorf("%w: answered %d", provider.ErrNotProvider, apiErr.StatusCode)
	}
	return transportError(ctx, err)
}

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
