package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/couchnighthq/couchnight-cue/internal/routes"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// write is one SetGlobalConfigEntry call the recorder saw.
type write struct {
	key   string
	value map[string]any
}

// recorder stands in for Silo's plugin host. It records every config write
// and fails each one when err is set.
type recorder struct {
	mu     sync.Mutex
	err    error
	writes []write
}

func (r *recorder) SetGlobalConfigEntry(_ context.Context, key string, value map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writes = append(r.writes, write{key: key, value: value})
	return r.err
}

func (r *recorder) calls() []write {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]write(nil), r.writes...)
}

var errHostDown = errors.New("host write failed")

// configEntry builds one Silo config entry.
func configEntry(t *testing.T, key string, value map[string]any) *pluginv1.ConfigEntry {
	t.Helper()
	v, err := structpb.NewStruct(value)
	if err != nil {
		t.Fatalf("structpb.NewStruct: %v", err)
	}
	return &pluginv1.ConfigEntry{Key: key, Value: v}
}

// holderFor returns running settings that point at address. model "" means
// Silo sent no "model" entry.
func holderFor(t *testing.T, address, apiKey, model string) *settings.Holder {
	t.Helper()
	entries := []*pluginv1.ConfigEntry{configEntry(t, settings.EntryKey, map[string]any{
		"provider":      "ollama",
		"address":       address,
		"api_key":       apiKey,
		"cloud_private": false,
		"chattiness":    "brief",
	})}
	if model != "" {
		entries = append(entries, configEntry(t, settings.ModelEntryKey, map[string]any{"model": model}))
	}
	h := &settings.Holder{}
	if err := h.Configure(context.Background(), entries); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	return h
}

// fixture is a Handler registered on a Router, with its recorder.
type fixture struct {
	holder *settings.Holder
	writer *recorder
	router *routes.Router
}

func newFixture(h *settings.Holder) *fixture {
	f := &fixture{holder: h, writer: &recorder{}, router: &routes.Router{}}
	New(h, f.writer, http.DefaultClient).Routes(f.router)
	return f
}

// call sends one request through the router as Silo would, with role as
// X-Silo-User-Role ("" sends no role header).
func (f *fixture) call(t *testing.T, role, method, path string, body []byte) *pluginv1.HandleHTTPResponse {
	t.Helper()
	headers := map[string]string{"X-Silo-User-Id": "1"}
	if role != "" {
		headers["X-Silo-User-Role"] = role
	}
	resp, err := f.router.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method: method, Path: path, Headers: headers, Body: body,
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
