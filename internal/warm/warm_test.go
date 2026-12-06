package warm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/couchnighthq/couchnight-cue/internal/check"
	"github.com/couchnighthq/couchnight-cue/internal/provider"
	"github.com/couchnighthq/couchnight-cue/internal/provider/fakeollama"
	"github.com/couchnighthq/couchnight-cue/internal/routes"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// holderFor returns running settings for provider at address with model.
func holderFor(t *testing.T, providerName, address, model string) *settings.Holder {
	t.Helper()
	v, err := structpb.NewStruct(map[string]any{"provider": providerName, "address": address, "model": model})
	if err != nil {
		t.Fatal(err)
	}
	h := &settings.Holder{}
	if err := h.Configure(context.Background(), []*pluginv1.ConfigEntry{{Key: settings.EntryKey, Value: v}}); err != nil {
		t.Fatal(err)
	}
	return h
}

// served wraps a router whose one route answers at once, as every Cue route
// is wrapped in main.go.
func served(w *Warmer) pluginv1.HttpRoutesServer {
	r := &routes.Router{}
	r.Register(http.MethodGet, "/v1/admin/models", func(context.Context, *pluginv1.HandleHTTPRequest) *pluginv1.HandleHTTPResponse {
		return &pluginv1.HandleHTTPResponse{StatusCode: 200, Body: []byte(`{"ok":true}`)}
	})
	return Routes(r, w)
}

// request sends one route request through srv with ctx and checks that the
// route itself answered.
func request(t *testing.T, ctx context.Context, srv pluginv1.HttpRoutesServer) {
	t.Helper()
	resp, err := srv.Handle(ctx, &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/v1/admin/models"})
	if err != nil || resp.GetStatusCode() != 200 || string(resp.GetBody()) != `{"ok":true}` {
		t.Fatalf("Handle = %v, %v; want the route's own 200 answer", resp, err)
	}
}

// waitIdle waits until no background load runs.
func waitIdle(t *testing.T, w *Warmer) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for w.busy.Load() {
		if time.Now().After(deadline) {
			t.Fatal("the background load did not end within 5 seconds")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestFirstRouteRequestWarmsSavedModel(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b", "qwen3:32b"}, Cold: true, LoadDelay: 300 * time.Millisecond})
	defer fake.Close()
	w := &Warmer{Holder: holderFor(t, "ollama", fake.URL, "qwen3:32b"), Client: http.DefaultClient}

	start := time.Now()
	request(t, context.Background(), served(w))
	if elapsed := time.Since(start); elapsed > 150*time.Millisecond {
		t.Fatalf("the route answered after %v, want it answered before the load ends", elapsed)
	}
	waitIdle(t, w)
	if fake.Loads() != 1 || !fake.IsLoaded("qwen3:32b") || fake.IsLoaded("gemma4:26b") {
		t.Fatalf("loads %d, qwen3:32b loaded %v, gemma4:26b loaded %v; want one load of the saved model",
			fake.Loads(), fake.IsLoaded("qwen3:32b"), fake.IsLoaded("gemma4:26b"))
	}
}

func TestConfigureAloneDoesNotWarm(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}, Cold: true})
	defer fake.Close()
	// Silo configures the Test connection copy too, which then never gets a
	// route request; a load started here would die with that copy.
	w := &Warmer{Holder: holderFor(t, "ollama", fake.URL, "gemma4:26b"), Client: http.DefaultClient}
	_ = served(w)

	time.Sleep(200 * time.Millisecond)
	if n := len(fake.AuthHeaders()); n != 0 || fake.Loads() != 0 {
		t.Fatalf("the fake got %d requests and %d loads, want none", n, fake.Loads())
	}
}

func TestNoSecondLoadWhileOneRuns(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}, Cold: true, LoadDelay: 500 * time.Millisecond})
	defer fake.Close()
	w := &Warmer{Holder: holderFor(t, "ollama", fake.URL, "gemma4:26b"), Client: http.DefaultClient}
	srv := served(w)

	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			request(t, context.Background(), srv)
		}()
	}
	wg.Wait()
	time.Sleep(100 * time.Millisecond)
	request(t, context.Background(), srv)
	waitIdle(t, w)
	if fake.Loads() != 1 || !fake.IsLoaded("gemma4:26b") {
		t.Fatalf("loads = %d, loaded %v; want one load", fake.Loads(), fake.IsLoaded("gemma4:26b"))
	}
}

func TestLoadedModelIsNotLoadedAgain(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:latest"}})
	defer fake.Close()
	w := &Warmer{Holder: holderFor(t, "ollama", fake.URL, "gemma4"), Client: http.DefaultClient}

	request(t, context.Background(), served(w))
	waitIdle(t, w)
	if len(fake.AuthHeaders()) == 0 {
		t.Fatal("the warmer did not ask which models are loaded")
	}
	if fake.Loads() != 0 {
		t.Fatalf("loads = %d, want none for a loaded model", fake.Loads())
	}
}

func TestRetriesAfterFailedLoad(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}, Cold: true, LoadFailures: 1})
	defer fake.Close()
	w := &Warmer{Holder: holderFor(t, "ollama", fake.URL, "gemma4:26b"), Client: http.DefaultClient}
	srv := served(w)

	request(t, context.Background(), srv)
	waitIdle(t, w)
	if fake.Loads() != 1 || fake.IsLoaded("gemma4:26b") {
		t.Fatalf("after the failed load: loads %d, loaded %v; want 1 and false", fake.Loads(), fake.IsLoaded("gemma4:26b"))
	}
	request(t, context.Background(), srv)
	waitIdle(t, w)
	if fake.Loads() != 2 || !fake.IsLoaded("gemma4:26b") {
		t.Fatalf("after the retry: loads %d, loaded %v; want 2 and true", fake.Loads(), fake.IsLoaded("gemma4:26b"))
	}
}

func TestReloadsAfterUnload(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}})
	defer fake.Close()
	w := &Warmer{Holder: holderFor(t, "ollama", fake.URL, "gemma4:26b"), Client: http.DefaultClient}
	srv := served(w)

	request(t, context.Background(), srv)
	waitIdle(t, w)
	if fake.Loads() != 0 {
		t.Fatalf("loads = %d before the unload, want none", fake.Loads())
	}
	// Ollama unloads a model when its keep-alive time runs out.
	fake.Unload("gemma4:26b")
	request(t, context.Background(), srv)
	waitIdle(t, w)
	if fake.Loads() != 1 || !fake.IsLoaded("gemma4:26b") {
		t.Fatalf("after the unload: loads %d, loaded %v; want 1 and true", fake.Loads(), fake.IsLoaded("gemma4:26b"))
	}
}

func TestWarmOutlivesTheRequest(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}, Cold: true, LoadDelay: 300 * time.Millisecond})
	defer fake.Close()
	w := &Warmer{Holder: holderFor(t, "ollama", fake.URL, "gemma4:26b"), Client: http.DefaultClient}

	ctx, cancel := context.WithCancel(context.Background())
	request(t, ctx, served(w))
	// Silo ends the route call once Cue answers.
	cancel()
	waitIdle(t, w)
	if fake.Loads() != 1 || fake.AbortedLoads() != 0 || !fake.IsLoaded("gemma4:26b") {
		t.Fatalf("loads %d, aborted %d, loaded %v; want one load that completed",
			fake.Loads(), fake.AbortedLoads(), fake.IsLoaded("gemma4:26b"))
	}
}

func TestLoadedCheckFailureStartsNoLoad(t *testing.T) {
	// /api/ps fails while /api/generate would work: Cue treats the model as
	// not loaded and starts no load; the next request asks again.
	var psCalls, loads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ps":
			psCalls.Add(1)
			http.Error(rw, `{"error":"boom"}`, http.StatusInternalServerError)
		case "/api/generate":
			loads.Add(1)
			_, _ = rw.Write([]byte(`{"done":true}`))
		default:
			http.NotFound(rw, r)
		}
	}))
	defer srv.Close()
	w := &Warmer{Holder: holderFor(t, "ollama", srv.URL, "gemma4:26b"), Client: http.DefaultClient}
	routesSrv := served(w)

	request(t, context.Background(), routesSrv)
	waitIdle(t, w)
	request(t, context.Background(), routesSrv)
	waitIdle(t, w)
	if psCalls.Load() != 2 || loads.Load() != 0 {
		t.Fatalf("ps calls %d, loads %d; want 2 checks and no load", psCalls.Load(), loads.Load())
	}

	// Nothing listens at the address: the route still answers and no load runs.
	closed := &Warmer{Holder: holderFor(t, "ollama", "http://127.0.0.1:1", "gemma4:26b"), Client: http.DefaultClient}
	request(t, context.Background(), served(closed))
	waitIdle(t, closed)
}

// noLoadAdapter is a provider adapter without Loaded and Load. It counts
// every call made to it.
type noLoadAdapter struct{ calls *atomic.Int32 }

func (a noLoadAdapter) CheckConnection(context.Context) error {
	a.calls.Add(1)
	return nil
}

func (a noLoadAdapter) ListModels(context.Context) ([]provider.Model, error) {
	a.calls.Add(1)
	return nil, nil
}

func (a noLoadAdapter) Chat(context.Context, provider.ChatRequest) (provider.ChatResponse, error) {
	a.calls.Add(1)
	return provider.ChatResponse{}, nil
}

func TestWarmSkipsProvidersWithoutLoad(t *testing.T) {
	var built, calls atomic.Int32
	provider.Register("warmtest-noload", "No load", func(*url.URL, string, *http.Client) provider.Adapter {
		built.Add(1)
		return noLoadAdapter{calls: &calls}
	})
	w := &Warmer{Holder: holderFor(t, "warmtest-noload", "http://127.0.0.1:1", "some-model"), Client: http.DefaultClient}

	request(t, context.Background(), served(w))
	waitIdle(t, w)
	if built.Load() != 1 || calls.Load() != 0 {
		t.Fatalf("adapters built %d, calls %d; want the adapter built and never called", built.Load(), calls.Load())
	}
}

func TestCheckPassesAfterWarm(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}, Cold: true, LoadDelay: 500 * time.Millisecond})
	defer fake.Close()
	h := holderFor(t, "ollama", fake.URL, "gemma4:26b")
	w := &Warmer{Holder: h, Client: http.DefaultClient}

	// Test connection on a cold model gives up before the model loads.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	first := check.Run(ctx, h.Settings(), http.DefaultClient)
	cancel()
	if first.OK || first.Results[3].Message != check.MsgLoading {
		t.Fatalf("first check = %+v, want %q", first.Results, check.MsgLoading)
	}

	request(t, context.Background(), served(w))
	waitIdle(t, w)

	ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	second := check.Run(ctx, h.Settings(), http.DefaultClient)
	if !second.OK {
		t.Fatalf("second check = %+v, want all four passed", second.Results)
	}
	for _, r := range second.Results {
		if !r.Passed {
			t.Fatalf("check %s = %q, want passed", r.Name, r.Message)
		}
	}
}
