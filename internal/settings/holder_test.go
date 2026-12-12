package settings

import (
	"context"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
)

func TestHolderKeepsTheConfiguredSettings(t *testing.T) {
	var h Holder
	if h.Settings() != Defaults() || h.Model() != DefaultModel {
		t.Fatalf("before Configure: %+v, model %q, want the defaults", h.Settings(), h.Model())
	}
	err := h.Configure(context.Background(), []*pluginv1.ConfigEntry{entry(t, EntryKey, map[string]any{
		"address": "http://ollama.test:11434",
		"api_key": "sk-secret",
		"model":   "qwen3:32b",
	})})
	if err != nil {
		t.Fatalf("Configure = %v", err)
	}
	s := h.Settings()
	if h.Model() != "qwen3:32b" || s.Model != "qwen3:32b" || s.APIKey != "sk-secret" || s.Address != "http://ollama.test:11434" {
		t.Fatalf("after Configure: %+v, model %q", s, h.Model())
	}
}
