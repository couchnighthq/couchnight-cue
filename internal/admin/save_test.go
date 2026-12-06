package admin

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/couchnighthq/couchnight-cue/internal/check"
	"github.com/couchnighthq/couchnight-cue/internal/provider/fakeollama"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

func save(t *testing.T, f *fixture, body string) SaveModelResponse {
	t.Helper()
	resp := f.call(t, "admin", "PUT", "/v1/admin/model", []byte(body))
	if resp.GetStatusCode() != 200 {
		t.Fatalf("PUT %s = %d %s, want 200", body, resp.GetStatusCode(), resp.GetBody())
	}
	var got SaveModelResponse
	decode(t, resp, &got)
	return got
}

// refused sends body and wants status with error code and no write.
func refused(t *testing.T, f *fixture, body string, status int32, code string) {
	t.Helper()
	before := len(f.writer.calls())
	resp := f.call(t, "admin", "PUT", "/v1/admin/model", []byte(body))
	if resp.GetStatusCode() != status || errorCode(t, resp) != code {
		t.Fatalf("PUT %q = %d %s, want %d %s", body, resp.GetStatusCode(), resp.GetBody(), status, code)
	}
	if got := len(f.writer.calls()); got != before {
		t.Fatalf("PUT %q made %d writes, want none", body, got-before)
	}
}

func twoModels() *fakeollama.Server {
	return fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b", "qwen3:32b"}})
}

func TestWritesOnlyTheModelEntry(t *testing.T) {
	fake := twoModels()
	defer fake.Close()
	f := newFixture(holderFor(t, fake.URL, "sk-secret", "gemma4:26b"))

	save(t, f, `{"model":"  qwen3:32b "}`)
	want := []write{{key: settings.ModelEntryKey, value: map[string]any{"model": "qwen3:32b"}}}
	if got := f.writer.calls(); !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %+v, want %+v", got, want)
	}
}

func TestRunningSettingsUseTheNewModel(t *testing.T) {
	fake := twoModels()
	defer fake.Close()
	f := newFixture(holderFor(t, fake.URL, "sk-secret", "gemma4:26b"))
	before := f.holder.Settings()

	got := save(t, f, `{"model":"qwen3:32b"}`)
	if got.Model != "qwen3:32b" {
		t.Fatalf("response model = %q, want qwen3:32b", got.Model)
	}
	after := f.holder.Settings()
	if after.Model != "qwen3:32b" {
		t.Fatalf("running model = %q, want qwen3:32b", after.Model)
	}
	after.Model = before.Model
	if after != before {
		t.Fatalf("other settings changed: %+v, want %+v", after, before)
	}
}

func TestRefusesABlankModel(t *testing.T) {
	f := newFixture(holderFor(t, closedAddress(), "", "gemma4:26b"))
	for _, body := range []string{`{"model":""}`, `{"model":"   "}`, `{}`} {
		refused(t, f, body, 400, "model_required")
	}
}

func TestModelLengthLimit(t *testing.T) {
	fake := twoModels()
	defer fake.Close()
	f := newFixture(holderFor(t, fake.URL, "", "gemma4:26b"))

	// Characters, not bytes: "é" is two bytes.
	longest := strings.Repeat("é", 200)
	got := save(t, f, `{"model":"`+longest+`"}`)
	if got.Model != longest || f.holder.Model() != longest {
		t.Fatalf("a 200-character model was not saved: response %q, running %q", got.Model, f.holder.Model())
	}
	refused(t, f, `{"model":"`+longest+`x"}`, 400, "model_too_long")
	if f.holder.Model() != longest {
		t.Fatalf("running model changed after a refused save")
	}
}

func TestRefusesAMalformedBody(t *testing.T) {
	f := newFixture(holderFor(t, closedAddress(), "", "gemma4:26b"))
	for _, body := range []string{``, `not json`, `{"model":5}`, `["qwen3:32b"]`} {
		refused(t, f, body, 400, "bad_body")
	}
}

func TestFailedWriteKeepsTheOldModel(t *testing.T) {
	fake := twoModels()
	defer fake.Close()
	f := newFixture(holderFor(t, fake.URL, "", "gemma4:26b"))
	f.writer.err = errHostDown

	resp := f.call(t, "admin", "PUT", "/v1/admin/model", []byte(`{"model":"qwen3:32b"}`))
	if resp.GetStatusCode() != 502 || errorCode(t, resp) != "save_failed" {
		t.Fatalf("PUT = %d %s, want 502 save_failed", resp.GetStatusCode(), resp.GetBody())
	}
	if strings.Contains(string(resp.GetBody()), errHostDown.Error()) {
		t.Fatalf("body %s repeats the host's error", resp.GetBody())
	}
	if f.holder.Model() != "gemma4:26b" {
		t.Fatalf("running model = %q, want gemma4:26b", f.holder.Model())
	}
	if fake.ChatCount() != 0 {
		t.Fatalf("checks ran after a failed write")
	}
}

func TestReturnsTheFourChecks(t *testing.T) {
	fake := twoModels()
	defer fake.Close()
	f := newFixture(holderFor(t, fake.URL, "", "gemma4:26b"))

	got := save(t, f, `{"model":"qwen3:32b"}`)
	want := []check.Result{
		{Name: check.NameAddress, Passed: true, Message: check.MsgPassed},
		{Name: check.NameAPIKey, Passed: true, Message: check.MsgNotNeeded},
		{Name: check.NameModel, Passed: true, Message: check.MsgPassed},
		{Name: check.NameToolCall, Passed: true, Message: check.MsgPassed},
	}
	if !reflect.DeepEqual(got.Checks, want) {
		t.Fatalf("checks = %+v, want %+v", got.Checks, want)
	}
}

func TestSlowToolCallReportsModelLoading(t *testing.T) {
	t.Parallel()
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}, ChatDelay: 30 * time.Second})
	defer fake.Close()
	f := newFixture(holderFor(t, fake.URL, "", "gemma4:26b"))

	start := time.Now()
	got := save(t, f, `{"model":"gemma4:26b"}`)
	if elapsed := time.Since(start); elapsed > 9*time.Second {
		t.Fatalf("answered after %v, want within 9s", elapsed)
	}
	if len(got.Checks) != 4 || got.Checks[3].Passed || got.Checks[3].Message != check.MsgLoading {
		t.Fatalf("checks = %+v, want the tool call to report %q", got.Checks, check.MsgLoading)
	}
	if f.holder.Model() != "gemma4:26b" || len(f.writer.calls()) != 1 {
		t.Fatalf("the model was not saved before the checks ran")
	}
}

func TestCheckAgainRerunsTheChecks(t *testing.T) {
	fake := twoModels()
	defer fake.Close()
	f := newFixture(holderFor(t, fake.URL, "", "gemma4:26b"))

	first := save(t, f, `{"model":"qwen3:32b"}`)
	second := save(t, f, `{"model":"qwen3:32b"}`)
	if len(first.Checks) != 4 || !reflect.DeepEqual(first.Checks, second.Checks) {
		t.Fatalf("first %+v, second %+v, want the same four checks twice", first.Checks, second.Checks)
	}
	if fake.ChatCount() != 2 {
		t.Fatalf("the fake got %d tool calls, want 2 (one per save)", fake.ChatCount())
	}
}

func TestSavesAnUnlistedModel(t *testing.T) {
	fake := twoModels()
	defer fake.Close()
	f := newFixture(holderFor(t, fake.URL, "", "gemma4:26b"))

	got := save(t, f, `{"model":"mistral:7b"}`)
	if f.holder.Model() != "mistral:7b" || len(f.writer.calls()) != 1 {
		t.Fatalf("running model %q, writes %v, want mistral:7b saved", f.holder.Model(), f.writer.calls())
	}
	if len(got.Checks) != 4 || got.Checks[2].Name != check.NameModel || got.Checks[2].Passed {
		t.Fatalf("checks = %+v, want the model check to fail", got.Checks)
	}
}
