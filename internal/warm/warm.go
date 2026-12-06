// Package warm loads the saved model into the provider's memory in the
// background, so that Test connection does not have to wait for it.
//
// Ollama loads a model on the first request that names it, which can take
// longer than Test connection's 17 seconds. When the request that started a
// load disconnects before the load ends, Ollama aborts the load. Test
// connection runs in a temporary copy of Cue that Silo stops as soon as the
// check returns (silo-server internal/plugins/service_connection.go:156-180),
// so a load started there always dies. The running Cue, which serves the
// web routes, starts the load instead: on each route request it asks the
// provider whether the saved model is loaded and, when it is not, starts one
// load that no request's end can cancel.
//
// Cue does not load at start (Runtime.Configure), because Silo also
// configures the Test connection copy (silo-server
// internal/pluginhost/host.go:336-338), which never gets a route request.
package warm

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/couchnighthq/couchnight-cue/internal/provider"
	// Every provider adapter registers itself so provider.New can build it.
	_ "github.com/couchnighthq/couchnight-cue/internal/provider/adapters"
	"github.com/couchnighthq/couchnight-cue/internal/routes"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// LoadLimit bounds one background load, including the loaded-model check.
// A large model on a slow disk takes minutes; none takes this long.
const LoadLimit = 10 * time.Minute

// Warmer loads the saved model in the running Cue. Its zero busy flag means
// no load runs. It is safe for concurrent use.
type Warmer struct {
	// Holder holds the running (saved) settings.
	Holder *settings.Holder
	// Client sends the provider requests; nil means http.DefaultClient.
	Client *http.Client

	busy atomic.Bool // one load at a time; cleared when it ends, failed or not
}

// Kick returns at once. Unless a load already runs, it starts one in the
// background: it asks the provider whether the saved model is loaded and,
// when it is not, loads it. The background work uses its own context, bound
// only by LoadLimit, so the end of the request that called Kick does not
// cancel it. A provider whose adapter is not a provider.Loader gets no
// request. When the loaded-model check fails (the provider is unreachable or
// answers with an error), Cue treats the model as not loaded and starts no
// load; the next route request checks again. A failed load is also retried
// on the next route request.
func (w *Warmer) Kick() {
	if !w.busy.CompareAndSwap(false, true) {
		return
	}
	s := w.Holder.Settings()
	go func() {
		defer w.busy.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), LoadLimit)
		defer cancel()
		w.warm(ctx, s)
	}()
}

func (w *Warmer) warm(ctx context.Context, s settings.Settings) {
	adapter, err := provider.New(s, w.Client)
	if err != nil {
		return
	}
	loader, ok := adapter.(provider.Loader)
	if !ok {
		return
	}
	loaded, err := loader.Loaded(ctx, s.Model)
	if err != nil || loaded {
		return
	}
	// A failed load needs no handling here: busy clears and the next route
	// request starts a new one.
	_ = loader.Load(ctx, s.Model)
}

// server is the HttpRoutes service main.go gives Silo: it kicks the warmer,
// then lets the router answer.
type server struct {
	pluginv1.UnimplementedHttpRoutesServer
	next *routes.Router
	w    *Warmer
}

// Routes returns Cue's HttpRoutes service: for every request it calls
// w.Kick() and then lets next answer.
func Routes(next *routes.Router, w *Warmer) pluginv1.HttpRoutesServer {
	return &server{next: next, w: w}
}

func (s *server) Handle(ctx context.Context, req *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	s.w.Kick()
	return s.next.Handle(ctx, req)
}
