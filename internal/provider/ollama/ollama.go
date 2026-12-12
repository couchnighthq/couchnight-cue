// Package ollama is Cue's adapter for Ollama, a server that runs language
// models locally. It speaks Ollama's HTTP API:
//
//   - GET  /api/version  answers {"version": "..."}; used to check the address.
//   - GET  /api/tags     lists the models Ollama has pulled.
//   - POST /api/chat     runs one chat turn; with "stream": false Ollama
//     answers once, with the whole message. "format" holds the answer to a
//     JSON schema and "think": false turns a reasoning model's reasoning off.
//   - GET  /api/ps       lists the models loaded into memory.
//   - POST /api/generate with a model and no prompt loads the model into
//     memory and answers once it is loaded.
//
// Ollama itself has no API keys. When the owner sets one, Cue sends it as a
// Bearer header, for an Ollama that sits behind a proxy which checks keys.
package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/couchnighthq/couchnight-cue/internal/provider"
)

// Name is the provider type name, the same one Silo's own AI settings use.
const Name = "ollama"

func init() {
	provider.Register(Name, "Ollama", func(base *url.URL, apiKey string, client *http.Client) provider.Adapter {
		return &Adapter{base: base, apiKey: apiKey, client: client}
	})
}

// Ollama loads a model into memory on first use, so the adapter is a Loader.
var _ provider.Loader = (*Adapter)(nil)

// Adapter talks to one Ollama server.
type Adapter struct {
	base   *url.URL
	apiKey string
	client *http.Client
}

// maxBody caps how much of an answer Cue reads, so a wrong address that
// streams a large file cannot fill memory.
const maxBody = 8 << 20

// CheckConnection asks Ollama for its version. The request carries no API
// key. An answer of 401 or 403 means a proxy that checks keys answered, so
// the address counts as reachable and ListModels then checks the key.
func (a *Adapter) CheckConnection(ctx context.Context) error {
	status, body, err := a.do(ctx, http.MethodGet, "/api/version", nil, false)
	if err != nil {
		return err
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return nil
	}
	if status != http.StatusOK {
		return fmt.Errorf("%w: /api/version answered %d", provider.ErrNotProvider, status)
	}
	var v struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(body, &v) != nil || v.Version == "" {
		return fmt.Errorf("%w: /api/version answered without a version", provider.ErrNotProvider)
	}
	return nil
}

// ListModels returns the models Ollama has pulled.
func (a *Adapter) ListModels(ctx context.Context) ([]provider.Model, error) {
	status, body, err := a.do(ctx, http.MethodGet, "/api/tags", nil, true)
	if err != nil {
		return nil, err
	}
	if err := keyError(status); err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("%w: /api/tags answered %d", provider.ErrNotProvider, status)
	}
	var tags struct {
		Models []struct {
			Name  string `json:"name"`
			Model string `json:"model"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &tags); err != nil {
		return nil, fmt.Errorf("%w: /api/tags answer is not JSON", provider.ErrNotProvider)
	}
	out := make([]provider.Model, 0, len(tags.Models))
	for _, m := range tags.Models {
		id := m.Name
		if id == "" {
			id = m.Model
		}
		if id != "" {
			out = append(out, provider.Model{ID: id})
		}
	}
	return out, nil
}

// Loaded reports whether Ollama holds model in memory, from /api/ps. A name
// without a tag matches the ":latest" model, as Ollama does.
func (a *Adapter) Loaded(ctx context.Context, model string) (bool, error) {
	status, body, err := a.do(ctx, http.MethodGet, "/api/ps", nil, true)
	if err != nil {
		return false, err
	}
	if err := keyError(status); err != nil {
		return false, err
	}
	if status != http.StatusOK {
		return false, fmt.Errorf("%w: /api/ps answered %d", provider.ErrNotProvider, status)
	}
	var ps struct {
		Models []struct {
			Name  string `json:"name"`
			Model string `json:"model"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &ps); err != nil {
		return false, fmt.Errorf("%w: /api/ps answer is not JSON", provider.ErrNotProvider)
	}
	alt := ""
	if !strings.Contains(model, ":") {
		alt = model + ":latest"
	}
	for _, m := range ps.Models {
		for _, id := range []string{m.Name, m.Model} {
			if id != "" && (id == model || id == alt) {
				return true, nil
			}
		}
	}
	return false, nil
}

// loadBody is a generate request with no prompt, which makes Ollama load the
// model and answer without generating anything. It sets no keep_alive, so
// the Ollama server's own keep-alive time (5 minutes by default) applies.
type loadBody struct {
	Model  string `json:"model"`
	Stream bool   `json:"stream"`
}

// Load asks Ollama to load model into memory and waits until it has.
func (a *Adapter) Load(ctx context.Context, model string) error {
	payload, err := json.Marshal(loadBody{Model: model, Stream: false})
	if err != nil {
		return fmt.Errorf("encode load request: %w", err)
	}
	status, _, err := a.do(ctx, http.MethodPost, "/api/generate", payload, true)
	if err != nil {
		return err
	}
	if err := keyError(status); err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("ollama load answered %d", status)
	}
	return nil
}

type chatTool struct {
	Type     string       `json:"type"`
	Function chatFunction `json:"function"`
}

type chatFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

type chatBody struct {
	Model    string             `json:"model"`
	Messages []provider.Message `json:"messages"`
	Tools    []chatTool         `json:"tools,omitempty"`
	Format   map[string]any     `json:"format,omitempty"`
	Think    bool               `json:"think"`
	Stream   bool               `json:"stream"`
}

// Chat sends one chat turn with stream off and returns Ollama's answer.
//
// It always sends "think": a model that reasons (gemma4, qwen3) otherwise
// reasons by default, which made each of Cue's calls take 6 to 17 seconds
// instead of 1 to 2. Ollama accepts "think": false for models that cannot
// reason.
//
// A Format becomes Ollama's "format": the JSON schema Ollama holds the
// answer's text to while the model writes it. Ollama has no field for the
// schema's name, so the name goes in the schema's "title" when it has none.
func (a *Adapter) Chat(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	body := chatBody{Model: req.Model, Messages: req.Messages, Think: req.Think, Stream: false}
	if req.Format != nil && req.Format.Schema != nil {
		body.Format = maps.Clone(req.Format.Schema)
		if _, ok := body.Format["title"]; !ok && req.Format.Name != "" {
			body.Format["title"] = req.Format.Name
		}
	}
	if body.Messages == nil {
		body.Messages = []provider.Message{}
	}
	for _, t := range req.Tools {
		body.Tools = append(body.Tools, chatTool{Type: "function", Function: chatFunction{
			Name: t.Name, Description: t.Description, Parameters: t.Parameters,
		}})
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return provider.ChatResponse{}, fmt.Errorf("encode chat request: %w", err)
	}
	status, answer, err := a.do(ctx, http.MethodPost, "/api/chat", payload, true)
	if err != nil {
		return provider.ChatResponse{}, err
	}
	if err := keyError(status); err != nil {
		return provider.ChatResponse{}, err
	}
	if status != http.StatusOK {
		// Ollama answers 400 with "... does not support tools" for a model
		// whose template has no tool support.
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(answer, &e) == nil && strings.Contains(e.Error, "does not support tools") {
			return provider.ChatResponse{}, provider.ErrNoTools
		}
		return provider.ChatResponse{}, fmt.Errorf("ollama chat answered %d", status)
	}
	var out struct {
		Message struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				Function struct {
					Name      string         `json:"name"`
					Arguments map[string]any `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
	}
	if err := json.Unmarshal(answer, &out); err != nil {
		return provider.ChatResponse{}, fmt.Errorf("%w: chat answer is not JSON", provider.ErrNotProvider)
	}
	resp := provider.ChatResponse{Content: out.Message.Content}
	for _, c := range out.Message.ToolCalls {
		resp.ToolCalls = append(resp.ToolCalls, provider.ToolCall{Name: c.Function.Name, Arguments: c.Function.Arguments})
	}
	return resp, nil
}

// keyError maps 401 and 403 to ErrKeyRefused.
func keyError(status int) error {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return provider.ErrKeyRefused
	}
	return nil
}

// do sends one request and reads the answer. A transport failure returns
// ctx's error when ctx has ended, and ErrUnreachable otherwise.
func (a *Adapter) do(ctx context.Context, method, path string, payload []byte, withKey bool) (int, []byte, error) {
	u := *a.base
	u.Path = a.base.Path + path
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: build request", provider.ErrUnreachable)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if withKey && a.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+a.apiKey)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 0, nil, ctxErr
		}
		return 0, nil, fmt.Errorf("%w: %s %s", provider.ErrUnreachable, method, path)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 0, nil, ctxErr
		}
		return 0, nil, fmt.Errorf("%w: read answer to %s %s", provider.ErrUnreachable, method, path)
	}
	return resp.StatusCode, data, nil
}
