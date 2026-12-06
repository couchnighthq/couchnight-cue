// Package modelclient is Cue's language model as the ask code sees it
// (ask.Model). It holds the HTTP client, so the ask code never does: the ask
// code must not be able to reach Silo (internal/ask/imports_test.go).
//
// Each call builds the provider adapter from the running settings, so a
// changed address or model applies on the next call.
package modelclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/couchnighthq/couchnight-cue/internal/ask"
	"github.com/couchnighthq/couchnight-cue/internal/provider"
	// Every package that calls provider.New loads the adapters.
	_ "github.com/couchnighthq/couchnight-cue/internal/provider/adapters"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// ErrNoToolCall means the model answered without calling the tool it was
// given, or with arguments Cue cannot read.
var ErrNoToolCall = errors.New("modelclient: the model did not call the tool")

// Client implements ask.Model over the provider in the running settings.
type Client struct {
	holder *settings.Holder
	client *http.Client
}

var _ ask.Model = (*Client)(nil)

// New returns a client that reads the provider settings from h and sends
// every request through client (nil: http.DefaultClient).
func New(h *settings.Holder, client *http.Client) *Client {
	return &Client{holder: h, client: client}
}

// call sends one chat turn offering tool, and decodes the arguments of the
// model's call to it into out.
func (c *Client) call(ctx context.Context, system, user string, tool provider.Tool, out any) error {
	s := c.holder.Settings()
	a, err := provider.New(s, c.client)
	if err != nil {
		return err
	}
	resp, err := a.Chat(ctx, provider.ChatRequest{
		Model: s.Model,
		Messages: []provider.Message{
			{Role: "system", Content: system},
			{Role: "user", Content: user},
		},
		Tools: []provider.Tool{tool},
	})
	if err != nil {
		return err
	}
	for _, tc := range resp.ToolCalls {
		if tc.Name != tool.Name {
			continue
		}
		raw, err := json.Marshal(tc.Arguments)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrNoToolCall, err)
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("%w: %v", ErrNoToolCall, err)
		}
		return nil
	}
	return ErrNoToolCall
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
