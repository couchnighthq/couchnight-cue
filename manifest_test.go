package main

import (
	"encoding/json"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/capability"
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

func TestManifestDeclaresModelEntryAndAdminRoutes(t *testing.T) {
	m, err := manifest.Load(manifestJSON)
	if err != nil {
		t.Fatalf("manifest.Load: %v", err)
	}
	if err := manifest.Validate(m); err != nil {
		t.Fatalf("manifest.Validate: %v", err)
	}

	var model, main *pluginv1.ConfigSchema
	for _, s := range m.GetGlobalConfigSchema() {
		switch s.GetKey() {
		case settings.ModelEntryKey:
			model = s
		case settings.EntryKey:
			main = s
		}
	}
	if model == nil || model.GetRequired() {
		t.Fatalf("model entry = %v, want an entry with required false", model)
	}
	if main == nil || field(t, main, "model") != nil {
		t.Fatal("the settings entry is missing or still has a model field")
	}

	type route struct {
		id, method, path, access string
		navigable                bool
		kind, label              string
	}
	want := []route{
		{"admin-models", "GET", "/v1/admin/models", "admin", false, "", ""},
		{"admin-model", "PUT", "/v1/admin/model", "admin", false, "", ""},
		{"admin-model-page", "GET", "/admin/model/", "admin", true, "admin", "Cue model"},
	}
	got := map[string]route{}
	for _, r := range m.GetHttpRoutes() {
		got[r.GetId()] = route{r.GetId(), r.GetMethod(), r.GetPath(), r.GetAccess(), r.GetNavigable(), r.GetNavigationKind(), r.GetNavigationLabel()}
	}
	for _, w := range want {
		if got[w.id] != w {
			t.Fatalf("route %q = %+v, want %+v", w.id, got[w.id], w)
		}
	}
}
