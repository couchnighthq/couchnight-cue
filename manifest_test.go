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
	if got, _ := json.Marshal(optionValues(provider)); string(got) != `["ollama","openai","openrouter","groq","gemini","anthropic","custom"]` {
		t.Fatalf("provider options = %s, want the seven provider types", got)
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
