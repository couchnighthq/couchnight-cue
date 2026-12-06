// Package check runs Cue's configuration check: four checks, in order, that
// tell the owner whether Cue can use the model provider in its settings.
//
//  1. address:   the provider answers at the address.
//  2. api_key:   the provider accepts the API key (or needs none). A cloud
//     provider that needs a key and has none fails here without a keyed
//     request; refused keys, missing payment, rate limits and redirects
//     each get their own message.
//  3. model:     the model is in the provider's model list.
//  4. tool_call: the model answers a test request by calling a tool, which
//     Cue needs for everything it does.
//
// The first check that fails marks the later ones "not run". Silo runs the
// check when the owner presses Test connection on Cue's settings form (see
// Server); Cue's model page runs it after a save.
//
// Messages never contain the API key or the address, and never repeat the
// provider's own error text, which can echo the key.
package check

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/couchnighthq/couchnight-cue/internal/provider"
	// Every adapter registers itself with the provider package.
	_ "github.com/couchnighthq/couchnight-cue/internal/provider/adapters"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// Result is one check's outcome.
type Result struct {
	// Name is "address", "api_key", "model" or "tool_call".
	Name string `json:"name"`
	// Passed is true when the check passed; "not needed" counts as passed.
	Passed bool `json:"passed"`
	// Message is "passed", "not needed", "not run", or why the check failed.
	Message string `json:"message"`
}

// Report is the outcome of all four checks. OK is true only when all pass.
type Report struct {
	OK      bool
	Results []Result
}

// The check names, in the order Run runs them.
const (
	NameAddress  = "address"
	NameAPIKey   = "api_key"
	NameModel    = "model"
	NameToolCall = "tool_call"
)

// Fixed messages.
const (
	MsgPassed           = "passed"
	MsgNotNeeded        = "not needed"
	MsgNotRun           = "not run"
	MsgUnreachable      = "address unreachable"
	MsgUnreachableTime  = "address unreachable: no answer within the time limit"
	MsgKeyRefused       = "API key refused"
	MsgKeyMissing       = "the address asks for an API key and none is set"
	MsgNoTools          = "model cannot call tools"
	MsgLoading          = "model is loading, try again"
	MsgToolCallFailed   = "the test tool call failed"
	MsgModelListBroken  = "the model list could not be read"
	MsgBadAddress       = "address is not an http or https URL"
	MsgKeyMissingCloud  = "missing, this provider needs one"
	MsgNoAccess         = "the provider denied access, check the key's permissions"
	MsgPayment          = "the provider requires payment, check the account's balance"
	MsgRateLimited      = "the provider is limiting requests, try again later"
	MsgRedirected       = "the provider redirected the request, enter the address it redirects to"
	MsgKeyNeedsHTTPS    = "Cue sends a cloud API key only to an https address"
	testToolName        = "confirm_ready"
	testToolDescription = "Confirms that the assistant is ready. Call it with status set to ready."
)

// labels are the names the one-line message uses for each check.
var labels = map[string]string{
	NameAddress:  "Address",
	NameAPIKey:   "API key",
	NameModel:    "Model",
	NameToolCall: "Tool call",
}

// Message joins the results into one line for the owner, for example
// "Address: passed. API key: not needed. Model: model gemma4:26x not found.
// Tool call: not run."
func (r Report) Message() string {
	parts := make([]string, 0, len(r.Results))
	for _, res := range r.Results {
		label := labels[res.Name]
		if label == "" {
			label = res.Name
		}
		parts = append(parts, label+": "+res.Message+".")
	}
	return strings.Join(parts, " ")
}

// Run runs the four checks against s. Its only time limit is ctx's deadline:
// when the deadline passes during the tool call the model is still loading;
// when it passes earlier the address did not answer. client nil means
// http.DefaultClient.
func Run(ctx context.Context, s settings.Settings, client *http.Client) Report {
	results := []Result{
		{Name: NameAddress, Message: MsgNotRun},
		{Name: NameAPIKey, Message: MsgNotRun},
		{Name: NameModel, Message: MsgNotRun},
		{Name: NameToolCall, Message: MsgNotRun},
	}
	report := func() Report {
		ok := true
		for _, r := range results {
			ok = ok && r.Passed
		}
		return Report{OK: ok, Results: results}
	}
	pass := func(i int, msg string) { results[i].Passed, results[i].Message = true, msg }
	fail := func(i int, msg string) Report { results[i].Message = msg; return report() }

	adapter, err := provider.New(s, client)
	switch {
	case errors.Is(err, provider.ErrUnsupportedProvider):
		return fail(0, fmt.Sprintf("provider %s is not supported yet", s.Provider))
	case err != nil:
		return fail(0, MsgBadAddress)
	}

	// 1. The address answers.
	if err := adapter.CheckConnection(ctx); err != nil {
		return fail(0, early(ctx, err, s))
	}
	pass(0, MsgPassed)

	// 2. The key is accepted: the model list is the first call that carries it.
	models, err := adapter.ListModels(ctx)
	if err != nil {
		switch {
		case ctx.Err() != nil:
			return fail(1, MsgUnreachableTime)
		case errors.Is(err, provider.ErrKeyRefused) && s.APIKey == "":
			return fail(1, MsgKeyMissing)
		case providerFailure(err) != "":
			return fail(1, providerFailure(err))
		case errors.Is(err, provider.ErrUnreachable):
			return fail(1, MsgUnreachable)
		default:
			return fail(1, MsgModelListBroken)
		}
	}
	if s.APIKey == "" {
		pass(1, MsgNotNeeded)
	} else {
		pass(1, MsgPassed)
	}

	// 3. The model is in the list.
	if !hasModel(models, s.Model) {
		return fail(2, fmt.Sprintf("model %s not found", s.Model))
	}
	pass(2, MsgPassed)

	// 4. The model calls the test tool.
	resp, err := adapter.Chat(ctx, provider.ChatRequest{
		Model: s.Model,
		Messages: []provider.Message{
			{Role: "user", Content: "Call the " + testToolName + " tool with status set to ready. Do not answer in text."},
		},
		Tools: []provider.Tool{{
			Name:        testToolName,
			Description: testToolDescription,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"status": map[string]any{"type": "string"}},
				"required":   []any{"status"},
			},
		}},
	})
	switch {
	case err != nil && ctx.Err() != nil:
		return fail(3, MsgLoading)
	case errors.Is(err, provider.ErrNoTools):
		return fail(3, MsgNoTools)
	case providerFailure(err) != "":
		return fail(3, providerFailure(err))
	case errors.Is(err, provider.ErrUnreachable):
		return fail(3, MsgUnreachable)
	case err != nil:
		return fail(3, MsgToolCallFailed)
	}
	for _, c := range resp.ToolCalls {
		if c.Name == testToolName {
			pass(3, MsgPassed)
			return report()
		}
	}
	return fail(3, MsgNoTools)
}

// providerFailure words the key, account and redirect errors an adapter
// returns, or gives "" for any other error. It uses Cue's own words, never
// the provider's text, which can echo the key.
func providerFailure(err error) string {
	switch {
	case errors.Is(err, provider.ErrKeyMissing):
		return MsgKeyMissingCloud
	case errors.Is(err, provider.ErrKeyRefused):
		return MsgKeyRefused
	case errors.Is(err, provider.ErrNoAccess):
		return MsgNoAccess
	case errors.Is(err, provider.ErrPayment):
		return MsgPayment
	case errors.Is(err, provider.ErrRateLimited):
		return MsgRateLimited
	case errors.Is(err, provider.ErrRedirected):
		return MsgRedirected
	case errors.Is(err, provider.ErrKeyNeedsHTTPS):
		return MsgKeyNeedsHTTPS
	}
	return ""
}

// early words a failure of the address check.
func early(ctx context.Context, err error, s settings.Settings) string {
	switch {
	case ctx.Err() != nil:
		return MsgUnreachableTime
	case errors.Is(err, provider.ErrNotProvider):
		return "not an " + provider.DisplayName(s.Provider) + " server"
	default:
		return MsgUnreachable
	}
}

// hasModel reports whether want is in models. A name without a tag matches
// the ":latest" model, as Ollama does: "gemma4" matches "gemma4:latest".
func hasModel(models []provider.Model, want string) bool {
	alt := ""
	if !strings.Contains(want, ":") {
		alt = want + ":latest"
	}
	for _, m := range models {
		if m.ID == want || (alt != "" && m.ID == alt) {
			return true
		}
	}
	return false
}
