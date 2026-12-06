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
	"time"

	sdkruntime "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtime"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtimehost"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/couchnighthq/couchnight-cue/internal/ask"
	"github.com/couchnighthq/couchnight-cue/internal/check"
	"github.com/couchnighthq/couchnight-cue/internal/modelclient"
	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
	"github.com/couchnighthq/couchnight-cue/internal/routes"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

//go:embed manifest.json
var manifestJSON []byte

// version replaces the manifest's version; the Makefile sets it with -ldflags.
var version = ""

func main() {
	holder := &settings.Holder{}
	client := &http.Client{}
	router := &routes.Router{}
	// The ask routes get no HTTP client and no Silo host client: Cue answers
	// asks only from the results the app posts, and never calls Silo. The
	// model client holds the HTTP client, and the profile store reaches
	// Silo's instance state only through hostState's two methods.
	routes.RegisterAsk(router, routes.AskDeps{
		Jobs:     ask.NewStore(time.Now),
		Settings: holder,
		Profiles: profilestore.New(hostState{}),
		Model:    modelclient.New(holder, client),
	})
	routes.RegisterPage(router)

	sdkruntime.ServeManifestWithOptions(manifestJSON, version,
		sdkruntime.CapabilityServers{HttpRoutes: router},
		sdkruntime.WithConfigure(holder.Configure),
		sdkruntime.WithConfigurationChecks(&check.Server{Timeout: check.DefaultTimeout, Client: client}),
	)
}

// errNoHost means Silo has not connected its host service yet (a short
// moment at startup).
var errNoHost = errors.New("silo host not connected yet")

// hostState is Silo's instance state as the profile store sees it: read and
// conditional write of one key, nothing else of the host client. On an older
// Silo that keeps no versions, writes fall back to last-write-wins.
type hostState struct{}

func (hostState) Read(ctx context.Context, key string) ([]byte, int64, error) {
	h := sdkruntime.Host()
	if h == nil {
		return nil, 0, errNoHost
	}
	st, err := h.ReadInstanceStateVersion(ctx, key)
	if errors.Is(err, runtimehost.ErrInstanceStateUnversioned) {
		value, _, err := h.ReadInstanceState(ctx, key)
		return value, 0, err
	}
	if err != nil {
		return nil, 0, err
	}
	return st.Value, st.Version, nil
}

func (hostState) Write(ctx context.Context, key string, value []byte, expectedVersion int64) (int64, error) {
	h := sdkruntime.Host()
	if h == nil {
		return 0, errNoHost
	}
	version, err := h.WriteInstanceStateIf(ctx, key, value, expectedVersion)
	switch {
	case errors.Is(err, runtimehost.ErrInstanceStateUnversioned):
		err = h.WriteInstanceState(ctx, key, value)
	case errors.Is(err, runtimehost.ErrInstanceStateConflict):
		err = profilestore.ErrConflict
	}
	if status.Code(err) == codes.ResourceExhausted {
		err = profilestore.ErrKeyLimit
	}
	return version, err
}
