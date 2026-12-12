package admin

import (
	"net/http"
	"testing"

	"github.com/couchnighthq/couchnight-cue/internal/provider/fakeollama"
)

func TestRefusesNonAdminCallers(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}})
	defer fake.Close()
	f := newFixture(holderFor(t, "ollama", fake.URL, "", "gemma4:26b"), http.DefaultClient)

	for _, role := range []string{"user", ""} {
		resp := f.call(t, role, "GET", "/v1/admin/models")
		if resp.GetStatusCode() != 403 || errorCode(t, resp) != "admin_only" {
			t.Fatalf("role %q GET /v1/admin/models = %d %s, want 403 admin_only", role, resp.GetStatusCode(), resp.GetBody())
		}
	}
	if got := fake.AuthHeaders(); len(got) != 0 {
		t.Fatalf("the fake got %d requests, want none", len(got))
	}
}

func TestModelPageRoutesAreGone(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}})
	defer fake.Close()
	f := newFixture(holderFor(t, "ollama", fake.URL, "", "gemma4:26b"), http.DefaultClient)

	for _, r := range []struct{ method, path string }{
		{"PUT", "/v1/admin/model"},
		{"GET", "/admin/model/"},
	} {
		resp := f.call(t, "admin", r.method, r.path)
		if resp.GetStatusCode() != 404 || errorCode(t, resp) != "not_found" {
			t.Fatalf("%s %s = %d %s, want 404 not_found", r.method, r.path, resp.GetStatusCode(), resp.GetBody())
		}
	}
}
