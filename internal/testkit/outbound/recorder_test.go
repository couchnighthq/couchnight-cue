package outbound

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeTB stands in for *testing.T so this test can check that the recorder
// fails a test, without failing this one.
type fakeTB struct {
	cleanups []func()
	errors   []string
}

func (f *fakeTB) Helper()                           {}
func (f *fakeTB) Cleanup(fn func())                 { f.cleanups = append(f.cleanups, fn) }
func (f *fakeTB) Errorf(format string, args ...any) { f.errors = append(f.errors, fmt.Sprintf(format, args...)) }

// finish runs the cleanups the way the testing package does: last first.
func (f *fakeTB) finish() {
	for i := len(f.cleanups) - 1; i >= 0; i-- {
		f.cleanups[i]()
	}
}

func get(t *testing.T, url string, headers map[string]string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}

func TestRecorderFlagsSiloRequests(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer other.Close()

	cases := []struct {
		name    string
		url     func(r *Recorder) string
		headers map[string]string
		want    string // part of the failure message; empty means no failure
	}{
		{name: "plain request elsewhere", url: func(*Recorder) string { return other.URL + "/api/tags" }},
		{name: "request to the fake Silo", url: func(r *Recorder) string { return r.SiloURL + "/api/v2/me" }, want: "Silo"},
		{name: "Silo API key", url: func(*Recorder) string { return other.URL }, headers: map[string]string{"Authorization": "Bearer sa_secret"}, want: "sa_"},
		{name: "Silo API key, lowercase scheme", url: func(*Recorder) string { return other.URL }, headers: map[string]string{"Authorization": "bearer sa_secret"}, want: "sa_"},
		{name: "profile id header", url: func(*Recorder) string { return other.URL }, headers: map[string]string{"X-Profile-Id": "p1"}, want: "X-Profile-Id"},
		{name: "profile token header", url: func(*Recorder) string { return other.URL }, headers: map[string]string{"X-Profile-Token": "tok"}, want: "X-Profile-Token"},
		{name: "provider key is allowed", url: func(*Recorder) string { return other.URL }, headers: map[string]string{"Authorization": "Bearer ollama-key"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before := http.DefaultTransport
			ft := &fakeTB{}
			rec := Install(ft)
			if http.DefaultTransport != rec {
				t.Fatal("Install did not set http.DefaultTransport")
			}
			get(t, c.url(rec), c.headers)
			if got := len(rec.Requests()); got != 1 {
				t.Fatalf("recorded %d requests, want 1", got)
			}
			ft.finish()
			if http.DefaultTransport != before {
				t.Fatal("cleanup did not restore http.DefaultTransport")
			}
			msg := strings.Join(ft.errors, "\n")
			if c.want == "" && msg != "" {
				t.Fatalf("recorder failed the test: %s", msg)
			}
			if c.want != "" && !strings.Contains(msg, c.want) {
				t.Fatalf("recorder errors = %q, want one naming %q", msg, c.want)
			}
		})
	}
}

// A request to the fake Silo server that skips http.DefaultTransport, for
// example from a client with its own transport, still fails the test.
func TestRecorderFlagsSiloRequestsThatSkipTheTransport(t *testing.T) {
	ft := &fakeTB{}
	rec := Install(ft)
	client := &http.Client{Transport: &http.Transport{}}
	resp, err := client.Get(rec.SiloURL + "/api/v2/catalog")
	if err == nil {
		_ = resp.Body.Close()
	}
	ft.finish()
	if !strings.Contains(strings.Join(ft.errors, "\n"), "fake Silo server") {
		t.Fatalf("recorder errors = %q, want one naming the fake Silo server", ft.errors)
	}
}
