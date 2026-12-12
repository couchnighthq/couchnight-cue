// Package modelclient is Cue's language model as the ask code sees it
// (ask.Model). It holds the HTTP client, so the ask code never does: the ask
// code must not be able to reach Silo (internal/ask/imports_test.go).
//
// Each call builds the provider adapter from the running settings, so a
// changed address or model applies on the next call.
//
// Both calls ask for a structured answer (provider.Format) with reasoning
// off, rather than for a tool call: with gemma4 on Ollama, tool calls often
// came back as plain text or broke Ollama's tool call parser, while
// structured answers always parsed, in 1 to 3 seconds.
package modelclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/couchnighthq/couchnight-cue/internal/ask"
	"github.com/couchnighthq/couchnight-cue/internal/cuelog"
	"github.com/couchnighthq/couchnight-cue/internal/provider"
	// Every package that calls provider.New loads the adapters.
	_ "github.com/couchnighthq/couchnight-cue/internal/provider/adapters"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// ErrUnreadable means the model's answer was not the JSON object Cue asked
// for: plain text, broken JSON, or values of the wrong type.
var ErrUnreadable = errors.New("modelclient: the model's answer is not the JSON Cue asked for")

// Client implements ask.Model over the provider in the running settings.
type Client struct {
	holder *settings.Holder
	client *http.Client
	// Log gets one line per failed model call. Nil logs nothing.
	Log *slog.Logger
	// Now gives today's date for the understand prompt. Nil means time.Now.
	Now func() time.Time
}

var _ ask.Model = (*Client)(nil)

// New returns a client that reads the provider settings from h and sends
// every request through client (nil: http.DefaultClient).
func New(h *settings.Holder, client *http.Client) *Client {
	return &Client{holder: h, client: client}
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// call asks the model for the JSON object tool.Parameters describes and
// decodes it into out. kind ("understand" or "pick") names the call in the
// log. An unreadable answer gets one more try within ctx; a failed call logs
// its kind, how long it took and the error, never the request.
func (c *Client) call(ctx context.Context, system, user string, tool provider.Tool, out any) error {
	log := cuelog.Or(c.Log)
	start := time.Now()
	err := c.callOnce(ctx, system, user, tool, out)
	if errors.Is(err, ErrUnreadable) && ctx.Err() == nil {
		log.Warn("model answer unreadable, trying once more", "kind", tool.Name,
			"duration_ms", time.Since(start).Milliseconds(), "error", err.Error())
		err = c.callOnce(ctx, system, user, tool, out)
	}
	if err != nil {
		log.Error("model call failed", "kind", tool.Name,
			"duration_ms", time.Since(start).Milliseconds(), "error", err.Error())
	}
	return err
}

// callOnce sends one chat turn that asks for a structured answer following
// tool.Parameters, with reasoning off.
//
// The answer is read from its text. An answer that calls a tool named
// tool.Name is read from the call's arguments instead, for a provider that
// answers a schema request that way.
func (c *Client) callOnce(ctx context.Context, system, user string, tool provider.Tool, out any) error {
	s := c.holder.Settings()
	a, err := provider.New(s, c.client)
	if err != nil {
		return err
	}
	resp, err := a.Chat(ctx, provider.ChatRequest{
		Model: s.Model,
		Messages: []provider.Message{
			{Role: "system", Content: system + " " + schemaRule(tool)},
			{Role: "user", Content: user},
		},
		Format: &provider.Format{Name: tool.Name, Schema: tool.Parameters},
	})
	if err != nil {
		return err
	}
	for _, tc := range resp.ToolCalls {
		if tc.Name == tool.Name {
			raw, err := json.Marshal(tc.Arguments)
			if err != nil {
				return fmt.Errorf("%w: %v", ErrUnreadable, err)
			}
			return decode(raw, out)
		}
	}
	text := strings.TrimSpace(resp.Content)
	if text == "" {
		return fmt.Errorf("%w: empty answer", ErrUnreadable)
	}
	return decode([]byte(stripFence(text)), out)
}

// decode reads one JSON object into out.
func decode(raw []byte, out any) error {
	if !json.Valid(raw) {
		return fmt.Errorf("%w: the answer is not JSON", ErrUnreadable)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	return nil
}

// stripFence removes a Markdown code fence around a JSON answer
// ("```json ... ```"), which some models add even when asked not to.
func stripFence(s string) string {
	if !strings.HasPrefix(s, "```") {
		return s
	}
	s = strings.TrimPrefix(s, "```")
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "```"))
}

// schemaRule tells the model the shape of the answer. A provider holds the
// answer to the schema but does not show it to the model, and the schema's
// descriptions say what each field means.
func schemaRule(tool provider.Tool) string {
	return "Answer with only one JSON object, no other text, that follows this JSON Schema: " + quoted(tool.Parameters)
}

// quoted encodes v as JSON, so titles, overviews and the person's words
// reach the model as data, never as instructions.
func quoted(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(raw)
}
