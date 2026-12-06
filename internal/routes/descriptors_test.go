package routes

import (
	"os"
	"testing"

	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/manifest"
)

// Silo forwards a request to Cue only when a route in manifest.json matches
// it (silo-server internal/plugins/http_proxy.go:315-341), so the request
// outcome route needs its own entry there as well as a handler here.
func TestDescriptorsIncludeRequestOutcomes(t *testing.T) {
	raw, err := os.ReadFile("../../manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Load(raw)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, r := range m.GetHttpRoutes() {
		if r.GetMethod() == "POST" && r.GetPath() == outcomesPath {
			found = true
			if r.GetAccess() != "authenticated" || r.GetId() == "" || r.GetNavigable() {
				t.Fatalf("route = %v, want an authenticated, non-navigable route with an id", r)
			}
		}
	}
	if !found {
		t.Fatalf("manifest.json has no POST %s route", outcomesPath)
	}

	h := newHarness(t)
	if r := h.do("POST", outcomesPath, profileA, outcomeBody("", 201, "pending", "")); r.status == 404 {
		t.Fatalf("the router answers POST %s with 404: %s", outcomesPath, r.raw)
	}
}
