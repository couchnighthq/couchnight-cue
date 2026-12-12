package check

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/couchnighthq/couchnight-cue/internal/provider/fakeollama"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// settingsFor returns the Contract defaults pointed at address with model.
func settingsFor(address, model string) settings.Settings {
	s := settings.Parse(nil)
	s.Address = address
	s.Model = model
	return s
}

func run(t *testing.T, s settings.Settings) Report {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return Run(ctx, s, http.DefaultClient)
}

// wantResults compares each check's name, passed flag and message.
func wantResults(t *testing.T, got Report, want ...Result) {
	t.Helper()
	if len(got.Results) != len(want) {
		t.Fatalf("got %d results %+v, want %d", len(got.Results), got.Results, len(want))
	}
	for i := range want {
		if got.Results[i] != want[i] {
			t.Fatalf("result %d = %+v, want %+v (all: %+v)", i, got.Results[i], want[i], got.Results)
		}
	}
}

func TestRunPassesWithToolCapableModel(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b", "qwen3:32b"}})
	defer fake.Close()

	got := run(t, settingsFor(fake.URL, "gemma4:26b"))
	if !got.OK {
		t.Fatalf("OK = false, results %+v", got.Results)
	}
	wantResults(t, got,
		Result{Name: "address", Passed: true, Message: "passed"},
		Result{Name: "api_key", Passed: true, Message: "not needed"},
		Result{Name: "model", Passed: true, Message: "passed"},
		Result{Name: "tool_call", Passed: true, Message: "passed"},
	)
	if want := "Address: passed. API key: not needed. Model: passed. Tool call: passed."; got.Message() != want {
		t.Fatalf("Message() = %q, want %q", got.Message(), want)
	}
}

func TestRunReportsUnreachableAddress(t *testing.T) {
	// Take a free port and close it, so nothing listens there.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := "http://" + l.Addr().String()
	l.Close()

	got := run(t, settingsFor(address, "gemma4:26b"))
	if got.OK {
		t.Fatal("OK = true for an unreachable address")
	}
	wantResults(t, got,
		Result{Name: "address", Passed: false, Message: "address unreachable"},
		Result{Name: "api_key", Passed: false, Message: "not run"},
		Result{Name: "model", Passed: false, Message: "not run"},
		Result{Name: "tool_call", Passed: false, Message: "not run"},
	)
}

func TestRunReportsBadAddress(t *testing.T) {
	for _, address := range []string{"", "   ", "ftp://ollama.test", "ollama.test:11434", "http://"} {
		s := settings.Parse(nil)
		s.Address = address
		got := run(t, s)
		if got.OK {
			t.Fatalf("OK = true for address %q", address)
		}
		wantResults(t, got,
			Result{Name: "address", Passed: false, Message: "address is not an http or https URL"},
			Result{Name: "api_key", Passed: false, Message: "not run"},
			Result{Name: "model", Passed: false, Message: "not run"},
			Result{Name: "tool_call", Passed: false, Message: "not run"},
		)
	}
}

func TestRunReportsNotOllama(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<html>router login</html>"))
	}))
	defer other.Close()

	got := run(t, settingsFor(other.URL, "gemma4:26b"))
	if got.OK {
		t.Fatal("OK = true for a server that is not Ollama")
	}
	wantResults(t, got,
		Result{Name: "address", Passed: false, Message: "not an Ollama server"},
		Result{Name: "api_key", Passed: false, Message: "not run"},
		Result{Name: "model", Passed: false, Message: "not run"},
		Result{Name: "tool_call", Passed: false, Message: "not run"},
	)
}

func TestRunReportsModelNotFound(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"qwen3:32b", "nomic-embed-text:latest", "gemma4:26b"}})
	defer fake.Close()

	got := run(t, settingsFor(fake.URL, "gemma4:26x"))
	if got.OK {
		t.Fatal("OK = true for a misspelt model")
	}
	wantResults(t, got,
		Result{Name: "address", Passed: true, Message: "passed"},
		Result{Name: "api_key", Passed: true, Message: "not needed"},
		Result{Name: "model", Passed: false, Message: "model gemma4:26x not found; the provider has gemma4:26b, qwen3:32b"},
		Result{Name: "tool_call", Passed: false, Message: "not run"},
	)
	if fake.ChatCount() != 0 {
		t.Fatalf("the fake got %d chat calls, want none", fake.ChatCount())
	}
	if want := "Model: model gemma4:26x not found; the provider has gemma4:26b, qwen3:32b."; !strings.Contains(got.Message(), want) || !strings.Contains(got.Message(), "Tool call: not run") {
		t.Fatalf("Message() = %q, want it to contain %q", got.Message(), want)
	}
}

func TestRunListsAtMost20Models(t *testing.T) {
	var models []string
	for i := 1; i <= 23; i++ {
		models = append(models, fmt.Sprintf("model-%02d:1b", i))
	}
	fake := fakeollama.New(fakeollama.Options{Models: models})
	defer fake.Close()

	got := run(t, settingsFor(fake.URL, "gemma4:26x"))
	want := "model gemma4:26x not found; the provider has " + strings.Join(models[:20], ", ") + " and 3 more"
	if got.OK || got.Results[2].Message != want {
		t.Fatalf("model result = %q, want %q", got.Results[2].Message, want)
	}
}

func TestRunReportsModelNotFoundOnEmptyProvider(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"nomic-embed-text:latest"}})
	defer fake.Close()

	got := run(t, settingsFor(fake.URL, "gemma4:26b"))
	want := "model gemma4:26b not found; the provider lists no chat models"
	if got.OK || got.Results[2].Message != want {
		t.Fatalf("model result = %q, want %q", got.Results[2].Message, want)
	}
}

func TestRunMatchesUntaggedModelToLatest(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:latest"}})
	defer fake.Close()

	if got := run(t, settingsFor(fake.URL, "gemma4")); !got.OK {
		t.Fatalf("gemma4 against gemma4:latest: %+v", got.Results)
	}
	// A tag other than latest does not match an untagged name.
	tagged := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}})
	defer tagged.Close()
	got := run(t, settingsFor(tagged.URL, "gemma4"))
	if got.OK || got.Results[2].Message != "model gemma4 not found; the provider has gemma4:26b" {
		t.Fatalf("gemma4 against gemma4:26b: %+v", got.Results)
	}
}

func TestRunRefusesModelWithoutToolSupport(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma:2b"}, Tools: fakeollama.ToolsUnsupported})
	defer fake.Close()

	got := run(t, settingsFor(fake.URL, "gemma:2b"))
	if got.OK {
		t.Fatal("OK = true for a model without tool support")
	}
	wantResults(t, got,
		Result{Name: "address", Passed: true, Message: "passed"},
		Result{Name: "api_key", Passed: true, Message: "not needed"},
		Result{Name: "model", Passed: true, Message: "passed"},
		Result{Name: "tool_call", Passed: false, Message: "model cannot call tools"},
	)
}

func TestRunRefusesAnswerWithoutToolCall(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma:2b"}, Tools: fakeollama.ToolsIgnored})
	defer fake.Close()

	got := run(t, settingsFor(fake.URL, "gemma:2b"))
	if got.OK {
		t.Fatal("OK = true for a model that answered without calling the tool")
	}
	wantResults(t, got,
		Result{Name: "address", Passed: true, Message: "passed"},
		Result{Name: "api_key", Passed: true, Message: "not needed"},
		Result{Name: "model", Passed: true, Message: "passed"},
		Result{Name: "tool_call", Passed: false, Message: "model cannot call tools"},
	)
}

func TestRunReportsLoadingModelAtDeadline(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}, ChatDelay: 10 * time.Second})
	defer fake.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	got := Run(ctx, settingsFor(fake.URL, "gemma4:26b"), http.DefaultClient)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Run took %v, want it to return by the 300ms deadline", elapsed)
	}
	wantResults(t, got,
		Result{Name: "address", Passed: true, Message: "passed"},
		Result{Name: "api_key", Passed: true, Message: "not needed"},
		Result{Name: "model", Passed: true, Message: "passed"},
		Result{Name: "tool_call", Passed: false, Message: "model is loading, try again"},
	)
}

func TestRunReportsSilentAddressAtDeadline(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}, VersionDelay: 10 * time.Second})
	defer fake.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	got := Run(ctx, settingsFor(fake.URL, "gemma4:26b"), http.DefaultClient)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Run took %v, want it to return by the 300ms deadline", elapsed)
	}
	wantResults(t, got,
		Result{Name: "address", Passed: false, Message: "address unreachable: no answer within the time limit"},
		Result{Name: "api_key", Passed: false, Message: "not run"},
		Result{Name: "model", Passed: false, Message: "not run"},
		Result{Name: "tool_call", Passed: false, Message: "not run"},
	)
}

func TestRunKeyRefusedAndNotNeeded(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}, Key: "right-key"})
	defer fake.Close()

	s := settingsFor(fake.URL, "gemma4:26b")
	s.APIKey = "wrong-key"
	got := run(t, s)
	wantResults(t, got,
		Result{Name: "address", Passed: true, Message: "passed"},
		Result{Name: "api_key", Passed: false, Message: "API key refused"},
		Result{Name: "model", Passed: false, Message: "not run"},
		Result{Name: "tool_call", Passed: false, Message: "not run"},
	)

	s.APIKey = "right-key"
	if got := run(t, s); !got.OK || got.Results[1] != (Result{Name: "api_key", Passed: true, Message: "passed"}) {
		t.Fatalf("right key: %+v", got.Results)
	}

	open := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}})
	defer open.Close()
	got = run(t, settingsFor(open.URL, "gemma4:26b"))
	if got.Results[1] != (Result{Name: "api_key", Passed: true, Message: "not needed"}) {
		t.Fatalf("empty key: %+v", got.Results[1])
	}
	for _, h := range open.AuthHeaders() {
		if h != "" {
			t.Fatalf("an empty key sent Authorization %q", h)
		}
	}
	if len(open.AuthHeaders()) == 0 {
		t.Fatal("the fake recorded no requests")
	}
}

func TestRunReportsMissingKey(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}, Key: "right-key"})
	defer fake.Close()

	got := run(t, settingsFor(fake.URL, "gemma4:26b"))
	wantResults(t, got,
		Result{Name: "address", Passed: true, Message: "passed"},
		Result{Name: "api_key", Passed: false, Message: "the address asks for an API key and none is set"},
		Result{Name: "model", Passed: false, Message: "not run"},
		Result{Name: "tool_call", Passed: false, Message: "not run"},
	)
}

func TestMessageOmitsAPIKey(t *testing.T) {
	const key = "sk-very-secret-key"
	cases := []fakeollama.Options{
		{Models: []string{"gemma4:26b"}, Key: "other"},
		{Models: []string{"gemma4:26b"}, Key: key, Tools: fakeollama.ToolsUnsupported},
		{Models: []string{}, Key: key},
		{Models: []string{"gemma4:26b"}, Key: key, EchoKey: true},
	}
	for i, opts := range cases {
		fake := fakeollama.New(opts)
		s := settingsFor(fake.URL, "gemma4:26b")
		s.APIKey = key
		got := run(t, s)
		fake.Close()
		msg := got.Message()
		if strings.Contains(msg, key) || strings.Contains(msg, fake.URL) {
			t.Fatalf("case %d: Message() = %q contains the key or the address", i, msg)
		}
		for _, r := range got.Results {
			if strings.Contains(r.Message, key) {
				t.Fatalf("case %d: result %+v contains the key", i, r)
			}
		}
	}
}

func TestRunRejectsUnsupportedProvider(t *testing.T) {
	s := settings.Parse(nil)
	s.Provider = "openai"
	got := run(t, s)
	if got.OK {
		t.Fatal("OK = true for provider openai")
	}
	wantResults(t, got,
		Result{Name: "address", Passed: false, Message: "provider openai is not supported yet"},
		Result{Name: "api_key", Passed: false, Message: "not run"},
		Result{Name: "model", Passed: false, Message: "not run"},
		Result{Name: "tool_call", Passed: false, Message: "not run"},
	)
}
