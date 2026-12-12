// Command couchnight-cue is Cue, CouchNight's assistant, packaged as a Silo
// plugin. Silo starts this binary as a separate process and talks to it over
// gRPC (a remote procedure call protocol); "couchnight-cue manifest" prints
// the plugin's manifest, which Silo reads when the file is uploaded.
package main

import (
	_ "embed"
	"net/http"
	"time"

	sdkruntime "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtime"

	"github.com/couchnighthq/couchnight-cue/internal/admin"
	"github.com/couchnighthq/couchnight-cue/internal/ask"
	"github.com/couchnighthq/couchnight-cue/internal/check"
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
	// The ask routes get no HTTP client: Cue answers asks only from the
	// results the app posts, and never calls Silo.
	routes.RegisterAsk(router, ask.NewStore(time.Now), holder)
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
