package settings

import (
	"context"
	"reflect"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
)

func TestHolderKeepsEntryAndSetsModel(t *testing.T) {
	var empty Holder
	if err := empty.Configure(context.Background(), nil); err != nil {
		t.Fatalf("Configure(nil) = %v", err)
	}
	if empty.Key() != ModelEntryKey {
		t.Fatalf("Key() = %q, want %q", empty.Key(), ModelEntryKey)
	}
	if empty.Entry() != nil {
		t.Fatalf("Entry() with nothing saved = %v, want nil", empty.Entry())
	}
	empty.SetModel("qwen3:32b")
	if want := map[string]any{"model": "qwen3:32b"}; !reflect.DeepEqual(empty.Entry(), want) {
		t.Fatalf("Entry() after SetModel = %v, want %v", empty.Entry(), want)
	}
	if empty.Model() != "qwen3:32b" || empty.Settings().Model != "qwen3:32b" {
		t.Fatalf("Model() = %q, Settings().Model = %q, want qwen3:32b", empty.Model(), empty.Settings().Model)
	}

	// The model entry as Silo sent it, with a field Cue does not know.
	sentModel := map[string]any{"model": "gemma4:26b", "note": "kept"}
	var h Holder
	err := h.Configure(context.Background(), []*pluginv1.ConfigEntry{
		entry(t, EntryKey, map[string]any{
			"address": "http://ollama.test:11434",
			"api_key": "sk-secret",
		}),
		entry(t, ModelEntryKey, sentModel),
	})
	if err != nil {
		t.Fatalf("Configure = %v", err)
	}
	if !reflect.DeepEqual(h.Entry(), sentModel) {
		t.Fatalf("Entry() = %v, want the entry Silo sent %v", h.Entry(), sentModel)
	}

	// Entry returns a copy: changing it does not change the holder.
	h.Entry()["model"] = "changed"
	if h.Model() != "gemma4:26b" {
		t.Fatalf("changing Entry()'s copy changed Model() to %q", h.Model())
	}

	h.SetModel("qwen3:32b")
	want := map[string]any{"model": "qwen3:32b", "note": "kept"}
	if !reflect.DeepEqual(h.Entry(), want) {
		t.Fatalf("Entry() after SetModel = %v, want %v", h.Entry(), want)
	}
	s := h.Settings()
	if h.Model() != "qwen3:32b" || s.Model != "qwen3:32b" {
		t.Fatalf("Model() = %q, Settings().Model = %q, want qwen3:32b", h.Model(), s.Model)
	}
	if s.APIKey != "sk-secret" || s.Address != "http://ollama.test:11434" {
		t.Fatalf("SetModel changed other settings: %+v", s)
	}
}
