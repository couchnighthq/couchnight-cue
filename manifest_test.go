package main

import (
	"context"
	"encoding/json"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/capability"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/manifest"

	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
	"github.com/couchnighthq/couchnight-cue/internal/routes"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

func field(t *testing.T, schema *pluginv1.ConfigSchema, key string) *pluginv1.AdminFormField {
	t.Helper()
	for _, f := range schema.GetAdminForm().GetFields() {
		if f.GetKey() == key {
			return f
		}
	}
	return nil
}

func optionValues(f *pluginv1.AdminFormField) []string {
	var out []string
	for _, o := range f.GetOptions() {
		out = append(out, o.GetValue())
	}
	return out
}

func TestManifestDeclaresSettings(t *testing.T) {
	m, err := manifest.Load(manifestJSON)
	if err != nil {
		t.Fatalf("manifest.Load: %v", err)
	}
	if err := manifest.Validate(m); err != nil {
		t.Fatalf("manifest.Validate: %v", err)
	}
	if m.GetPluginId() != "couchnight.cue" || m.GetSiloApiVersion() != "v1" {
		t.Fatalf("plugin_id %q silo_api_version %q", m.GetPluginId(), m.GetSiloApiVersion())
	}
	if len(m.GetCapabilities()) == 0 || m.GetCapabilities()[0].GetType() != capability.HTTPRoutes || m.GetCapabilities()[0].GetId() != "cue" {
		t.Fatalf("capabilities = %v, want http_routes.v1 id cue", m.GetCapabilities())
	}
	if p := m.GetSupportedPlatforms(); len(p) != 1 || p[0].GetOs() != "linux" || p[0].GetArch() != "amd64" {
		t.Fatalf("supported_platforms = %v, want linux/amd64", p)
	}
	if !manifest.SupportsConfigurationCheck(m) {
		t.Fatal("metadata.configuration_check is not true")
	}

	schemas := map[string]*pluginv1.ConfigSchema{}
	for _, s := range m.GetGlobalConfigSchema() {
		schemas[s.GetKey()] = s
	}
	if len(schemas) != 2 {
		t.Fatalf("global config entries = %d, want settings and model", len(schemas))
	}
	main := schemas[settings.EntryKey]
	if main == nil {
		t.Fatalf("no %q entry", settings.EntryKey)
	}

	key := field(t, main, "api_key")
	if key == nil || !key.GetSecret() || key.GetControl() != pluginv1.AdminFormControl_ADMIN_FORM_CONTROL_PASSWORD {
		t.Fatalf("api_key = %v, want a secret password field", key)
	}

	provider := field(t, main, "provider")
	if provider == nil || provider.GetControl() != pluginv1.AdminFormControl_ADMIN_FORM_CONTROL_SELECT {
		t.Fatalf("provider = %v, want a select", provider)
	}
	if got := optionValues(provider); len(got) != 1 || got[0] != "ollama" {
		t.Fatalf("provider options = %v, want only ollama", got)
	}

	// Chattiness is set per profile through /v1/profile/settings, not here.
	if field(t, main, "chattiness") != nil {
		t.Fatal("the settings entry still has a chattiness field; chattiness is set per profile")
	}
	var props struct {
		Properties map[string]any `json:"properties"`
	}
	if err := json.Unmarshal([]byte(main.GetJsonSchema()), &props); err != nil {
		t.Fatalf("settings json_schema: %v", err)
	}
	if _, ok := props.Properties["chattiness"]; ok {
		t.Fatal("the settings json_schema still declares chattiness")
	}

	for _, k := range []string{"address", "cloud_private"} {
		if field(t, main, k) == nil {
			t.Fatalf("settings entry has no %q field", k)
		}
	}
	if field(t, main, "model") != nil {
		t.Fatal("the settings entry still has a model field; model is its own entry")
	}

	model := schemas[settings.ModelEntryKey]
	if model == nil || model.GetRequired() {
		t.Fatalf("model entry = %v, want an entry with required false", model)
	}
	mf := field(t, model, "model")
	if mf == nil || mf.GetControl() != pluginv1.AdminFormControl_ADMIN_FORM_CONTROL_TEXT || mf.GetDefaultValue().GetStringValue() != settings.DefaultModel {
		t.Fatalf("model field = %v, want a text field with default %q", mf, settings.DefaultModel)
	}
	if len(model.GetAdminForm().GetFields()) != 1 {
		t.Fatalf("model entry has %d fields, want 1", len(model.GetAdminForm().GetFields()))
	}
}

func TestManifestDeclaresRoutes(t *testing.T) {
	m, err := manifest.Load(manifestJSON)
	if err != nil {
		t.Fatalf("manifest.Load: %v", err)
	}
	routes := map[string]*pluginv1.HttpRouteDescriptor{}
	for _, r := range m.GetHttpRoutes() {
		routes[r.GetMethod()+" "+r.GetPath()] = r
	}
	// Later changes add routes; these five must stay.
	for _, key := range []string{"GET /", "GET /v1/status", "POST /v1/asks", "GET /v1/asks/*", "POST /v1/asks/*"} {
		r := routes[key]
		if r == nil {
			t.Fatalf("manifest has no route %q", key)
		}
		if r.GetAccess() != "authenticated" {
			t.Fatalf("%s access = %q, want authenticated", key, r.GetAccess())
		}
		if r.GetId() == "" {
			t.Fatalf("%s has no id", key)
		}
		if key != "GET /" && r.GetNavigable() {
			t.Fatalf("%s is navigable; only the user page is", key)
		}
	}
	page := routes["GET /"]
	if !page.GetNavigable() || page.GetNavigationKind() != "user" || page.GetNavigationLabel() != "Cue" {
		t.Fatalf("GET / = %v, want a navigable user page labelled Cue", page)
	}
}

// The CouchNight app reads and changes a profile's chattiness through these
// two routes. Any signed-in profile may call them for itself, so they are
// authenticated, not admin, and they are not pages.
func TestManifestDeclaresProfileSettingsRoutes(t *testing.T) {
	m, err := manifest.Load(manifestJSON)
	if err != nil {
		t.Fatalf("manifest.Load: %v", err)
	}
	declared := map[string]*pluginv1.HttpRouteDescriptor{}
	for _, r := range m.GetHttpRoutes() {
		declared[r.GetMethod()+" "+r.GetPath()] = r
	}
	router := &routes.Router{}
	routes.RegisterProfile(router, profilestore.New(profilestore.NewFakeState()))
	for _, method := range []string{"GET", "PUT"} {
		key := method + " /v1/profile/settings"
		r := declared[key]
		if r == nil {
			t.Fatalf("manifest has no route %q", key)
		}
		if r.GetAccess() != "authenticated" || r.GetId() == "" || r.GetNavigable() {
			t.Fatalf("%s = %v, want an authenticated route with an id that is not navigable", key, r)
		}
		resp, err := router.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
			Method: method, Path: "/v1/profile/settings", Body: []byte(`{}`),
			Headers: map[string]string{"X-Silo-User-Id": "7", "X-Silo-User-Role": "user", "X-Silo-Profile-Id": "p1"},
		})
		if err != nil || resp.GetStatusCode() == 404 {
			t.Fatalf("router answers %s with %v %v, want a handler", key, resp.GetStatusCode(), err)
		}
	}
}
