package admin

import (
	"testing"

	"github.com/couchnighthq/couchnight-cue/internal/provider/fakeollama"
)

func TestRefusesNonAdminCallers(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}})
	defer fake.Close()
	f := newFixture(holderFor(t, fake.URL, "", "gemma4:26b"))

	routes := []struct{ method, path, body string }{
		{"GET", "/v1/admin/models", ""},
		{"PUT", "/v1/admin/model", `{"model":"qwen3:32b"}`},
		{"GET", "/admin/model/", ""},
	}
	for _, role := range []string{"user", ""} {
		for _, r := range routes {
			resp := f.call(t, role, r.method, r.path, []byte(r.body))
			if resp.GetStatusCode() != 403 || errorCode(t, resp) != "admin_only" {
				t.Fatalf("role %q %s %s = %d %s, want 403 admin_only", role, r.method, r.path, resp.GetStatusCode(), resp.GetBody())
			}
		}
	}
	if w := f.writer.calls(); len(w) != 0 {
		t.Fatalf("writes = %v, want none", w)
	}
	if f.holder.Model() != "gemma4:26b" {
		t.Fatalf("model = %q, want gemma4:26b unchanged", f.holder.Model())
	}
	if fake.ChatCount() != 0 {
		t.Fatalf("the fake got %d chat requests, want none", fake.ChatCount())
	}
}
