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

	sdkruntime "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtime"

	"github.com/couchnighthq/couchnight-cue/internal/admin"
	"github.com/couchnighthq/couchnight-cue/internal/check"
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
	admin.New(holder, hostWriter{}, client).Routes(router)

	sdkruntime.ServeManifestWithOptions(manifestJSON, version,
		sdkruntime.CapabilityServers{HttpRoutes: router},
		sdkruntime.WithConfigure(holder.Configure),
		sdkruntime.WithConfigurationChecks(&check.Server{Timeout: check.DefaultTimeout, Client: client}),
	)
}

// hostWriter stores a settings entry through Silo's plugin host. It asks the
// SDK for the host on every call, because the host connection exists only
// after Silo has started the plugin, not when main runs.
type hostWriter struct{}

func (hostWriter) SetGlobalConfigEntry(ctx context.Context, key string, value map[string]any) error {
	host := sdkruntime.Host()
	if host == nil {
		return errors.New("plugin host not connected yet")
	}
	return host.SetGlobalConfigEntry(ctx, key, value)
}
