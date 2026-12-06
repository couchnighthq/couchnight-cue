package settings

import (
	"context"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/structpb"
)

// entry builds one Silo config entry the way the host sends it.
func entry(t *testing.T, key string, value map[string]any) *pluginv1.ConfigEntry {
	t.Helper()
	s, err := structpb.NewStruct(value)
	if err != nil {
		t.Fatalf("build entry %q: %v", key, err)
	}
	return &pluginv1.ConfigEntry{Key: key, Value: s}
}

func TestParseDefaultsAndValues(t *testing.T) {
	got := Parse(nil)
	want := Settings{
		Provider:     "ollama",
		Address:      "http://192.168.1.224:11434",
		APIKey:       "",
		Model:        "gemma4:26b",
		CloudPrivate: true,
		Chattiness:   ChattinessNormal,
	}
	if got != want {
		t.Fatalf("Parse(nil) = %+v, want %+v", got, want)
	}

	got = Parse([]*pluginv1.ConfigEntry{
		entry(t, EntryKey, map[string]any{
			"provider":      "ollama",
			"address":       "https://ollama.example.test",
			"api_key":       "sk-secret",
			"cloud_private": false,
			"chattiness":    "brief",
		}),
		entry(t, ModelEntryKey, map[string]any{"model": "qwen3:32b"}),
	})
	want = Settings{
		Provider:     "ollama",
		Address:      "https://ollama.example.test",
		APIKey:       "sk-secret",
		Model:        "qwen3:32b",
		CloudPrivate: false,
		Chattiness:   ChattinessBrief,
	}
	if got != want {
		t.Fatalf("Parse(saved) = %+v, want %+v", got, want)
	}

	got = Parse([]*pluginv1.ConfigEntry{entry(t, EntryKey, map[string]any{"chattiness": "chatty"})})
	if got.Chattiness != ChattinessChatty {
		t.Fatalf("chattiness = %q, want chatty", got.Chattiness)
	}
}

func TestParseBadValuesFallBack(t *testing.T) {
	got := Parse([]*pluginv1.ConfigEntry{
		entry(t, EntryKey, map[string]any{
			"provider":      42.0,
			"address":       true,
			"api_key":       []any{"x"},
			"cloud_private": "yes",
			"chattiness":    "loud",
		}),
		entry(t, ModelEntryKey, map[string]any{"model": 7.0}),
		nil,
		{Key: "unknown"},
	})
	want := Parse(nil)
	if got != want {
		t.Fatalf("Parse(bad values) = %+v, want defaults %+v", got, want)
	}

	// A blank or malformed address and an unknown provider are kept, so the
	// configuration check can name them.
	got = Parse([]*pluginv1.ConfigEntry{entry(t, EntryKey, map[string]any{
		"provider": "openai",
		"address":  "not a url",
	})})
	if got.Provider != "openai" || got.Address != "not a url" {
		t.Fatalf("Parse kept provider %q address %q, want openai and the raw address", got.Provider, got.Address)
	}
	got = Parse([]*pluginv1.ConfigEntry{entry(t, EntryKey, map[string]any{"address": "  "})})
	if got.Address != "" {
		t.Fatalf("blank address = %q, want it kept as blank", got.Address)
	}

	var h Holder
	err := h.Configure(context.Background(), []*pluginv1.ConfigEntry{
		entry(t, EntryKey, map[string]any{"chattiness": 3.0, "address": nil}),
		entry(t, ModelEntryKey, map[string]any{"model": map[string]any{"x": 1.0}}),
	})
	if err != nil {
		t.Fatalf("Configure returned %v, want nil", err)
	}
	if h.Settings() != Parse(nil) {
		t.Fatalf("Holder after bad values = %+v, want defaults", h.Settings())
	}
}
