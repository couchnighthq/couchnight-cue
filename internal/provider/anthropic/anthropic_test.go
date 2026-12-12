package anthropic_test

import (
	"context"
	"testing"

	"github.com/couchnighthq/couchnight-cue/internal/provider"
	_ "github.com/couchnighthq/couchnight-cue/internal/provider/adapters"
	"github.com/couchnighthq/couchnight-cue/internal/provider/fakecloud"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

func TestAnthropicTrimsVersionSuffix(t *testing.T) {
	for _, suffix := range []string{"", "/v1", "/v1/"} {
		fake := fakecloud.New("anthropic", fakecloud.Options{Models: []string{"claude-test"}, Key: "made-up-anthropic-key"})
		s := settings.Defaults()
		s.Provider, s.Address, s.APIKey, s.Model = "anthropic", fake.Address+suffix, "made-up-anthropic-key", "claude-test"
		a, err := provider.New(s, fake.Client())
		if err != nil {
			t.Fatal(err)
		}
		resp, err := a.Chat(context.Background(), provider.ChatRequest{
			Model:    "claude-test",
			Messages: []provider.Message{{Role: "system", Content: "be brief"}, {Role: "user", Content: "hi"}},
			Tools:    []provider.Tool{{Name: "confirm_ready", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}}},
		})
		if err != nil || len(resp.ToolCalls) != 1 {
			t.Fatalf("address %q: Chat = %+v, %v", s.Address, resp, err)
		}
		chats := fake.Chats()
		fake.Close()
		if len(chats) != 1 || chats[0].Path != "/v1/messages" {
			t.Fatalf("address %q: chat requests %+v, want one to /v1/messages", s.Address, chats)
		}
	}
}
