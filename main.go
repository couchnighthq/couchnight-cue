// Command couchnight-cue is Cue, CouchNight's assistant, packaged as a Silo
// plugin. Silo starts this binary as a separate process and talks to it over
// gRPC (a remote procedure call protocol); "couchnight-cue manifest" prints
// the plugin's manifest, which Silo reads when the file is uploaded.
package main

import (
	"context"
	_ "embed"
	"errors"
	"net/http"
	"os"
	"time"

	sdkruntime "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtime"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtimehost"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/couchnighthq/couchnight-cue/internal/admin"
	"github.com/couchnighthq/couchnight-cue/internal/ask"
	"github.com/couchnighthq/couchnight-cue/internal/check"
	"github.com/couchnighthq/couchnight-cue/internal/cuelog"
	"github.com/couchnighthq/couchnight-cue/internal/modelclient"
	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
	"github.com/couchnighthq/couchnight-cue/internal/routes"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
	"github.com/couchnighthq/couchnight-cue/internal/warm"
)

//go:embed manifest.json
var manifestJSON []byte

// version replaces the manifest's version; the Makefile sets it with -ldflags.
var version = ""

func main() {
	holder := &settings.Holder{}
	client := &http.Client{}
	router := &routes.Router{}
	// Cue logs to stderr, which Silo's plugin host copies into its own log.
	log := cuelog.New(os.Stderr)
	model := modelclient.New(holder, client)
	model.Log = log
	// The ask routes get no HTTP client and no Silo host client: Cue answers
	// asks only from the results the app posts, and never calls Silo. The
	// model client holds the HTTP client, and the profile store reaches
	// Silo's instance state only through hostState's two methods.
	routes.RegisterAsk(router, routes.AskDeps{
		Jobs:     ask.NewStore(time.Now),
		Settings: holder,
		Profiles: profilestore.New(hostState{host: siloHost}),
		Model:    model,
		Log:      log,
	})
	routes.RegisterPage(router)
	admin.New(holder, client).Routes(router)

	sdkruntime.ServeManifestWithOptions(manifestJSON, version,
		// Every route request also loads the saved model into the
		// provider's memory when it is not loaded (see internal/warm).
		sdkruntime.CapabilityServers{HttpRoutes: warm.Routes(router, &warm.Warmer{Holder: holder, Client: client})},
		sdkruntime.WithConfigure(holder.Configure),
		sdkruntime.WithConfigurationChecks(&check.Server{Timeout: check.DefaultTimeout, Client: client}),
	)
}

// errNoHost means Silo has not connected its host service yet (a short
// moment at startup).
var errNoHost = errors.New("silo host not connected yet")

// stateHost is the part of Silo's host client that hostState uses.
// *runtimehost.Client implements it; tests use a fake.
type stateHost interface {
	ReadInstanceStateVersion(ctx context.Context, key string) (runtimehost.VersionedState, error)
	ReadInstanceState(ctx context.Context, key string) ([]byte, bool, error)
	WriteInstanceStateIf(ctx context.Context, key string, value []byte, expectedVersion int64) (int64, error)
	WriteInstanceState(ctx context.Context, key string, value []byte) error
}

// siloHost returns Silo's host client, or nil before Silo has connected it.
func siloHost() stateHost {
	if c := sdkruntime.Host(); c != nil {
		return c
	}
	return nil
}

// unversioned is the version hostState reports for a saved value on an
// older Silo that keeps no versions. The profile store reads version 0 as
// "no value", so a found value must report a version other than 0.
const unversioned = 1

// hostState is Silo's instance state as the profile store sees it: read and
// conditional write of one key, nothing else of the host client. On an older
// Silo that keeps no versions, reads report version 1 for a saved value and
// writes ignore the expected version, so the last write wins.
type hostState struct {
	host func() stateHost
}

func (s hostState) Read(ctx context.Context, key string) ([]byte, int64, error) {
	h := s.host()
	if h == nil {
		return nil, 0, errNoHost
	}
	st, err := h.ReadInstanceStateVersion(ctx, key)
	if errors.Is(err, runtimehost.ErrInstanceStateUnversioned) {
		value, found, err := h.ReadInstanceState(ctx, key)
		if err != nil || !found {
			return nil, 0, err
		}
		return value, unversioned, nil
	}
	if err != nil {
		return nil, 0, err
	}
	return st.Value, st.Version, nil
}

func (s hostState) Write(ctx context.Context, key string, value []byte, expectedVersion int64) (int64, error) {
	h := s.host()
	if h == nil {
		return 0, errNoHost
	}
	version, err := h.WriteInstanceStateIf(ctx, key, value, expectedVersion)
	switch {
	case errors.Is(err, runtimehost.ErrInstanceStateUnversioned):
		version, err = unversioned, h.WriteInstanceState(ctx, key, value)
	case errors.Is(err, runtimehost.ErrInstanceStateConflict):
		err = profilestore.ErrConflict
	}
	if status.Code(err) == codes.ResourceExhausted {
		err = profilestore.ErrKeyLimit
	}
	return version, err
}
