package main

import (
	"encoding/json"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/capability"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/config"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/manifest"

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

	schemas := m.GetGlobalConfigSchema()
	if len(schemas) != 1 || schemas[0].GetKey() != settings.EntryKey {
		t.Fatalf("global config entries = %v, want the one entry %q", schemas, settings.EntryKey)
	}
	main := schemas[0]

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

	chattiness := field(t, main, "chattiness")
	if chattiness == nil || chattiness.GetControl() != pluginv1.AdminFormControl_ADMIN_FORM_CONTROL_SELECT {
		t.Fatalf("chattiness = %v, want a select", chattiness)
	}
	if got, _ := json.Marshal(optionValues(chattiness)); string(got) != `["brief","normal","chatty"]` {
		t.Fatalf("chattiness options = %s, want brief, normal, chatty", got)
	}
	if chattiness.GetDefaultValue().GetStringValue() != "normal" {
		t.Fatalf("chattiness default = %v, want normal", chattiness.GetDefaultValue())
	}

	for _, k := range []string{"address", "cloud_private", "model"} {
		if field(t, main, k) == nil {
			t.Fatalf("settings entry has no %q field", k)
		}
	}
}

// settingsSchema returns the one config entry, "settings".
func settingsSchema(t *testing.T) *pluginv1.ConfigSchema {
	t.Helper()
	m, err := manifest.Load(manifestJSON)
	if err != nil {
		t.Fatalf("manifest.Load: %v", err)
	}
	for _, s := range m.GetGlobalConfigSchema() {
		if s.GetKey() == settings.EntryKey {
			return s
		}
	}
	t.Fatalf("no %q entry", settings.EntryKey)
	return nil
}

func TestManifestDeclaresOnePanelWithModelOptions(t *testing.T) {
	m, err := manifest.Load(manifestJSON)
	if err != nil {
		t.Fatalf("manifest.Load: %v", err)
	}
	if n := len(m.GetGlobalConfigSchema()); n != 1 {
		t.Fatalf("global config entries = %d, want 1, so the form shows one panel", n)
	}
	main := settingsSchema(t)

	mf := field(t, main, "model")
	if mf == nil || mf.GetControl() != pluginv1.AdminFormControl_ADMIN_FORM_CONTROL_TEXT {
		t.Fatalf("model field = %v, want a text control, so Silo's own web app shows a text box", mf)
	}
	if mf.GetDefaultValue().GetStringValue() != settings.DefaultModel {
		t.Fatalf("model default = %v, want %q", mf.GetDefaultValue(), settings.DefaultModel)
	}
	if mf.GetRequired() {
		t.Fatal("model field is required; an unsaved model uses the default")
	}

	var schema struct {
		Properties map[string]map[string]any `json:"properties"`
	}
	if err := json.Unmarshal([]byte(main.GetJsonSchema()), &schema); err != nil {
		t.Fatalf("settings json_schema: %v", err)
	}
	model := schema.Properties["model"]
	if model == nil || model["type"] != "string" {
		t.Fatalf("json_schema model property = %v, want a string", model)
	}
	if got := model["x-couchnight-options-route"]; got != "/v1/admin/models" {
		t.Fatalf("model x-couchnight-options-route = %v, want /v1/admin/models", got)
	}
}

func TestSettingsSchemaCompilesWithOptionsKeyword(t *testing.T) {
	schema, err := config.CompileSchema(settingsSchema(t).GetJsonSchema())
	if err != nil {
		t.Fatalf("CompileSchema: %v", err)
	}
	value := map[string]any{
		"provider":      "ollama",
		"address":       "http://192.168.1.224:11434",
		"api_key":       "",
		"model":         "qwen3:32b",
		"cloud_private": true,
		"chattiness":    "normal",
	}
	if err := schema.Validate(value); err != nil {
		t.Fatalf("Validate(%v): %v", value, err)
	}
}

func TestManifestDeclaresModelsRoute(t *testing.T) {
	m, err := manifest.Load(manifestJSON)
	if err != nil {
		t.Fatalf("manifest.Load: %v", err)
	}
	if err := manifest.Validate(m); err != nil {
		t.Fatalf("manifest.Validate: %v", err)
	}

	var models *pluginv1.HttpRouteDescriptor
	for _, r := range m.GetHttpRoutes() {
		if r.GetPath() == "/v1/admin/model" || r.GetPath() == "/admin/model/" {
			t.Fatalf("route %q still declares %s %s; the model page is gone", r.GetId(), r.GetMethod(), r.GetPath())
		}
		// The Cue page is a user menu entry (TestManifestDeclaresRoutes);
		// any other menu entry would put Cue in Silo's admin menu.
		if r.GetNavigationKind() != "user" && (r.GetNavigable() || r.GetNavigationKind() != "" || r.GetNavigationLabel() != "") {
			t.Fatalf("route %q has an admin menu entry; Cue declares none", r.GetId())
		}
		if r.GetId() == "admin-models" {
			models = r
		}
	}
	if models == nil || models.GetMethod() != "GET" || models.GetPath() != "/v1/admin/models" || models.GetAccess() != "admin" {
		t.Fatalf("admin-models = %v, want GET /v1/admin/models with access admin", models)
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
