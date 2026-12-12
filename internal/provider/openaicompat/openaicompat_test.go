package openaicompat_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/couchnighthq/couchnight-cue/internal/provider"
	_ "github.com/couchnighthq/couchnight-cue/internal/provider/adapters"
	"github.com/couchnighthq/couchnight-cue/internal/provider/fakecloud"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

func TestGeminiListsNativeChatModels(t *testing.T) {
	fake := fakecloud.New("gemini", fakecloud.Options{
		Models:        []string{"gemini-3-flash", "gemini-3-pro"},
		GeminiNonChat: []string{"text-embedding-005"},
		Key:           "made-up-gemini-key",
	})
	defer fake.Close()
	s := settings.Defaults()
	s.Provider, s.Address, s.APIKey = "gemini", fake.Address, "made-up-gemini-key"
	a, err := provider.New(s, fake.Client())
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.ListModels(context.Background())
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	want := []provider.Model{{ID: "gemini-3-flash"}, {ID: "gemini-3-pro"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("models = %v, want %v", got, want)
	}
	var native bool
	for _, r := range fake.Requests() {
		if r.Path == "/v1beta/models" && r.Header.Get("X-Goog-Api-Key") == "made-up-gemini-key" {
			native = true
		}
	}
	if !native {
		t.Fatalf("no request to Gemini's native list with x-goog-api-key: %+v", fake.Requests())
	}
}
