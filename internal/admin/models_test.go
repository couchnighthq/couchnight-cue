package admin

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/couchnighthq/couchnight-cue/internal/provider/fakeollama"
)

func getModels(t *testing.T, f *fixture) OptionsResponse {
	t.Helper()
	resp := f.call(t, "admin", "GET", "/v1/admin/models")
	if resp.GetStatusCode() != 200 {
		t.Fatalf("status = %d, body %s", resp.GetStatusCode(), resp.GetBody())
	}
	if ct := resp.GetHeaders()["Content-Type"]; ct != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	var got OptionsResponse
	decode(t, resp, &got)
	return got
}

func TestListsTheProvidersChatModels(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"qwen3:32b", "gemma4:26b", "llama3.2:3b"}})
	defer fake.Close()
	f := newFixture(holderFor(t, "ollama", fake.URL, "", "gemma4:26b"), http.DefaultClient)

	got := getModels(t, f)
	if !got.Success || got.Message == "" {
		t.Fatalf("success %v message %q, want success with a message", got.Success, got.Message)
	}
	want := []Option{
		{Value: "gemma4:26b", Label: "gemma4:26b"},
		{Value: "llama3.2:3b", Label: "llama3.2:3b"},
		{Value: "qwen3:32b", Label: "qwen3:32b"},
	}
	if !reflect.DeepEqual(got.Options, want) {
		t.Fatalf("options = %v, want %v", got.Options, want)
	}
}

func TestDropsModelsThatAreNotChatModels(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{
		"nomic-embed-text:latest", "mxbai-embed-large:latest", "whisper:large", "flux-image:1",
		"llama-guard3:8b", "gemma4:26b",
	}})
	defer fake.Close()
	f := newFixture(holderFor(t, "ollama", fake.URL, "", "gemma4:26b"), http.DefaultClient)

	got := getModels(t, f)
	if want := []Option{{Value: "gemma4:26b", Label: "gemma4:26b"}}; !reflect.DeepEqual(got.Options, want) {
		t.Fatalf("options = %v, want %v", got.Options, want)
	}
}

func TestEmptyListIsASuccess(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{})
	defer fake.Close()
	f := newFixture(holderFor(t, "ollama", fake.URL, "", "gemma4:26b"), http.DefaultClient)

	resp := f.call(t, "admin", "GET", "/v1/admin/models")
	if !strings.Contains(string(resp.GetBody()), `"options":[]`) {
		t.Fatalf("body %s, want options as an empty list, not null", resp.GetBody())
	}
	got := getModels(t, f)
	if !got.Success || len(got.Options) != 0 || got.Message != msgEmpty {
		t.Fatalf("got %+v, want success with no options and %q", got, msgEmpty)
	}
}

func TestUnreachableProviderReportsFailure(t *testing.T) {
	t.Run("nothing listens", func(t *testing.T) {
		f := newFixture(holderFor(t, "ollama", closedAddress(), "", "gemma4:26b"), http.DefaultClient)
		got := getModels(t, f)
		if got.Success || got.Message != msgUnreachable || len(got.Options) != 0 {
			t.Fatalf("got %+v, want failure with %q", got, msgUnreachable)
		}
	})
	t.Run("provider text that echoes the key is not passed on", func(t *testing.T) {
		fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}, Key: "right-key", EchoKey: true})
		defer fake.Close()
		f := newFixture(holderFor(t, "ollama", fake.URL, "wrong-key", "gemma4:26b"), http.DefaultClient)
		resp := f.call(t, "admin", "GET", "/v1/admin/models")
		if body := string(resp.GetBody()); strings.Contains(body, "wrong-key") || strings.Contains(body, "Bearer") || strings.Contains(body, fake.URL) {
			t.Fatalf("body %s repeats provider text, the key or the address", body)
		}
		got := getModels(t, f)
		if got.Success || got.Message != msgKeyRefused {
			t.Fatalf("got %+v, want failure with %q", got, msgKeyRefused)
		}
	})
}

func TestSlowProviderStopsAtTheListBudget(t *testing.T) {
	t.Parallel()
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}, TagsDelay: 30 * time.Second})
	defer fake.Close()
	f := newFixture(holderFor(t, "ollama", fake.URL, "", "gemma4:26b"), http.DefaultClient)

	start := time.Now()
	got := getModels(t, f)
	elapsed := time.Since(start)
	if got.Success || got.Message != msgTimeout {
		t.Fatalf("got %+v, want failure with %q", got, msgTimeout)
	}
	if elapsed < listBudget-time.Second || elapsed > listBudget+time.Second {
		t.Fatalf("answered after %v, want about %v", elapsed, listBudget)
	}
}
