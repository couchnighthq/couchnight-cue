package ollama

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/couchnighthq/couchnight-cue/internal/provider"
	"github.com/couchnighthq/couchnight-cue/internal/provider/fakeollama"
)

// adapterFor returns an Adapter for the server at address.
func adapterFor(t *testing.T, address, apiKey string) *Adapter {
	t.Helper()
	base, err := provider.ParseAddress(address)
	if err != nil {
		t.Fatalf("ParseAddress(%q): %v", address, err)
	}
	return &Adapter{base: base, apiKey: apiKey, client: http.DefaultClient}
}

func TestLoadedMatchesUntaggedToLatest(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:latest", "qwen3:32b"}})
	defer fake.Close()
	a := adapterFor(t, fake.URL, "")
	ctx := context.Background()

	for model, want := range map[string]bool{
		"gemma4":        true,
		"gemma4:latest": true,
		"qwen3:32b":     true,
		"qwen3":         false,
		"llama3.2:3b":   false,
	} {
		got, err := a.Loaded(ctx, model)
		if err != nil || got != want {
			t.Fatalf("Loaded(%q) = %v, %v; want %v, nil", model, got, err, want)
		}
	}

	fake.Unload("qwen3:32b")
	if got, err := a.Loaded(ctx, "qwen3:32b"); err != nil || got {
		t.Fatalf("Loaded after Unload = %v, %v; want false, nil", got, err)
	}
}

func TestLoadSendsModelWithoutPrompt(t *testing.T) {
	var (
		mu   sync.Mutex
		path string
		auth string
		body map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		path, auth = r.Method+" "+r.URL.Path, r.Header.Get("Authorization")
		body = nil
		_ = json.Unmarshal(raw, &body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"qwen3:32b","response":"","done":true,"done_reason":"load"}`))
	}))
	defer srv.Close()

	if err := adapterFor(t, srv.URL, "sk-secret").Load(context.Background(), "qwen3:32b"); err != nil {
		t.Fatalf("Load: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if path != "POST /api/generate" || auth != "Bearer sk-secret" {
		t.Fatalf("request = %s with Authorization %q, want POST /api/generate with the key", path, auth)
	}
	want := map[string]any{"model": "qwen3:32b", "stream": false}
	if len(body) != len(want) || body["model"] != want["model"] || body["stream"] != want["stream"] {
		t.Fatalf("body = %v, want exactly %v: no prompt and no keep_alive", body, want)
	}
}

// Chat always sends "think" (false unless asked), and a Format as Ollama's
// "format" schema with the name as its title, leaving the caller's schema
// unchanged.
func TestChatSendsThinkAndFormat(t *testing.T) {
	var (
		mu   sync.Mutex
		body map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		body = nil
		_ = json.Unmarshal(raw, &body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message":{"role":"assistant","content":"{\"query\":\"x\"}"},"done":true}`))
	}))
	defer srv.Close()
	a := adapterFor(t, srv.URL, "")

	schema := map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}}
	resp, err := a.Chat(context.Background(), provider.ChatRequest{Model: "gemma4", Format: &provider.Format{Name: "understand", Schema: schema}})
	if err != nil || resp.Content != `{"query":"x"}` {
		t.Fatalf("Chat = %+v, %v", resp, err)
	}
	mu.Lock()
	format, _ := body["format"].(map[string]any)
	think, sent := body["think"]
	_, tools := body["tools"]
	mu.Unlock()
	if format["title"] != "understand" || format["type"] != "object" || !sent || think != false || tools {
		t.Fatalf("body = %v, want the schema titled understand, think false, no tools", body)
	}
	if _, ok := schema["title"]; ok {
		t.Fatal("Chat changed the caller's schema")
	}

	if _, err := a.Chat(context.Background(), provider.ChatRequest{Model: "gemma4", Think: true}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if _, ok := body["format"]; ok || body["think"] != true {
		t.Fatalf("body = %v, want think true and no format", body)
	}
}
