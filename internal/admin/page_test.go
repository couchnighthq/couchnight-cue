package admin

import (
	"html"
	"strconv"
	"strings"
	"testing"

	"github.com/couchnighthq/couchnight-cue/internal/provider/fakeollama"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// page fetches the model page as an admin and checks its headers.
func page(t *testing.T, f *fixture) string {
	t.Helper()
	resp := f.call(t, "admin", "GET", "/admin/model/", nil)
	if resp.GetStatusCode() != 200 {
		t.Fatalf("page status = %d, body %s", resp.GetStatusCode(), resp.GetBody())
	}
	h := resp.GetHeaders()
	if h["Content-Type"] != "text/html; charset=utf-8" || h["Cache-Control"] != "no-store" {
		t.Fatalf("headers = %v, want text/html; charset=utf-8 and no-store", h)
	}
	return string(resp.GetBody())
}

func mustContain(t *testing.T, body string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(body, p) {
			t.Fatalf("page does not contain %q:\n%s", p, body)
		}
	}
}

func TestDropdownSelectsTheSavedModel(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b", "qwen3:32b"}})
	defer fake.Close()
	f := newFixture(holderFor(t, fake.URL, "", "qwen3:32b"))

	body := page(t, f)
	mustContain(t, body, `<select id="model"`,
		`<option value="gemma4:26b">gemma4:26b</option>`,
		`<option value="qwen3:32b" selected>qwen3:32b</option>`)
	if strings.Contains(body, `<input id="model"`) {
		t.Fatal("page shows the text field next to the dropdown")
	}
}

func TestKeepsAnUnlistedSavedModel(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}})
	defer fake.Close()
	f := newFixture(holderFor(t, fake.URL, "", "old:7b"))

	body := page(t, f)
	mustContain(t, body, `<option value="old:7b" selected>old:7b (not on the provider)</option>`,
		`<option value="gemma4:26b">gemma4:26b</option>`)
}

func TestTextFieldWhenNoModels(t *testing.T) {
	t.Run("empty list", func(t *testing.T) {
		fake := fakeollama.New(fakeollama.Options{})
		defer fake.Close()
		f := newFixture(holderFor(t, fake.URL, "", "qwen3:32b"))
		body := page(t, f)
		mustContain(t, body, `<input id="model" type="text" value="qwen3:32b"`, html.EscapeString(msgEmpty))
		if strings.Contains(body, "<select") {
			t.Fatal("page shows a dropdown for an empty list")
		}
	})
	t.Run("failed list", func(t *testing.T) {
		f := newFixture(holderFor(t, closedAddress(), "", "qwen3:32b"))
		body := page(t, f)
		mustContain(t, body, `<input id="model" type="text" value="qwen3:32b"`, html.EscapeString(msgUnreachable))
		if strings.Contains(body, "<select") {
			t.Fatal("page shows a dropdown for a failed list")
		}
	})
}

func TestEmbedsTheSaveFailureLines(t *testing.T) {
	f := newFixture(holderFor(t, closedAddress(), "", "gemma4:26b"))
	body := page(t, f)
	want := map[int]string{
		400: "Type a model name of 1 to 200 characters.",
		401: "Your sign-in on this page ran out. Open it again from the admin menu.",
		403: "Only an admin can change Cue's model.",
		502: "Silo did not save the model. Try again.",
		0:   "Silo did not save the model. Try again.",
	}
	for status, text := range want {
		if saveFailureText[status] != text {
			t.Fatalf("saveFailureText[%d] = %q, want %q", status, saveFailureText[status], text)
		}
	}
	for _, status := range []string{"400", "401", "403", "502", "0"} {
		n, _ := strconv.Atoi(status)
		mustContain(t, body, `data-status="`+status+`" hidden>`+html.EscapeString(saveFailureText[n])+`<`)
	}
	mustContain(t, body, `fetch("../../v1/admin/model"`)
}

func TestEscapesTheSavedModel(t *testing.T) {
	f := newFixture(holderFor(t, closedAddress(), "", `<script>alert(1)</script>`))
	body := page(t, f)
	if strings.Contains(body, `<script>alert(1)`) {
		t.Fatalf("page carries the saved model unescaped:\n%s", body)
	}
	mustContain(t, body, `&lt;script&gt;alert(1)&lt;/script&gt;`)
}

func TestNoSavedModelUsesTheDefault(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b", "qwen3:32b"}})
	defer fake.Close()
	f := newFixture(holderFor(t, fake.URL, "", ""))

	body := page(t, f)
	mustContain(t, body, `<option value="`+settings.DefaultModel+`" selected>`)

	save(t, f, `{"model":"qwen3:32b"}`)
	if w := f.writer.calls(); len(w) != 1 || w[0].key != settings.ModelEntryKey {
		t.Fatalf("writes = %+v, want one write to %q", w, settings.ModelEntryKey)
	}
}
