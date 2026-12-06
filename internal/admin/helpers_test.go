package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/couchnighthq/couchnight-cue/internal/routes"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// configEntry builds one Silo config entry.
func configEntry(t *testing.T, key string, value map[string]any) *pluginv1.ConfigEntry {
	t.Helper()
	v, err := structpb.NewStruct(value)
	if err != nil {
		t.Fatalf("structpb.NewStruct: %v", err)
	}
	return &pluginv1.ConfigEntry{Key: key, Value: v}
}

// holderFor returns running settings for the provider type name (such as
// "ollama") at address, with apiKey and model saved in the settings entry.
// model "" means no model was saved.
func holderFor(t *testing.T, provider, address, apiKey, model string) *settings.Holder {
	t.Helper()
	value := map[string]any{
		"provider":      provider,
		"address":       address,
		"api_key":       apiKey,
		"cloud_private": false,
		"chattiness":    "brief",
	}
	if model != "" {
		value["model"] = model
	}
	h := &settings.Holder{}
	if err := h.Configure(context.Background(), []*pluginv1.ConfigEntry{configEntry(t, settings.EntryKey, value)}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	return h
}

// fixture is a Handler registered on a Router.
type fixture struct {
	holder *settings.Holder
	router *routes.Router
}

// newFixture registers a Handler for h on a new Router. client sends the
// provider requests; a test against a fake with its own TLS client passes
// that client.
func newFixture(h *settings.Holder, client *http.Client) *fixture {
	f := &fixture{holder: h, router: &routes.Router{}}
	New(h, client).Routes(f.router)
	return f
}

// call sends one request through the router as Silo would, with role as
// X-Silo-User-Role ("" sends no role header).
func (f *fixture) call(t *testing.T, role, method, path string) *pluginv1.HandleHTTPResponse {
	t.Helper()
	headers := map[string]string{"X-Silo-User-Id": "1"}
	if role != "" {
		headers["X-Silo-User-Role"] = role
	}
	resp, err := f.router.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method: method, Path: path, Headers: headers,
	})
	if err != nil {
		t.Fatalf("Handle(%s %s): %v", method, path, err)
	}
	return resp
}

// decode reads a JSON response body into v.
func decode(t *testing.T, resp *pluginv1.HandleHTTPResponse, v any) {
	t.Helper()
	if err := json.Unmarshal(resp.GetBody(), v); err != nil {
		t.Fatalf("decode %q: %v", resp.GetBody(), err)
	}
}

// errorCode returns the "error" field of a JSON error body.
func errorCode(t *testing.T, resp *pluginv1.HandleHTTPResponse) string {
	t.Helper()
	var body struct {
		Error string `json:"error"`
	}
	decode(t, resp, &body)
	return body.Error
}

// closedAddress returns an http address where nothing listens.
func closedAddress() string { return "http://127.0.0.1:1" }
