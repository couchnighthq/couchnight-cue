// Package outbound is a test helper that records every HTTP request Cue sends
// while a test runs, and fails the test when Cue contacts Silo or sends a
// Silo credential.
//
// Cue must never call Silo or hold a Silo key: the app runs every Silo lookup
// with its own signed-in session, so Silo applies the profile's limits. Route
// tests call Install, which replaces http.DefaultTransport (the part of Go's
// HTTP client that sends each request) with a Recorder for the test's
// duration, and starts a fake Silo server that must never be reached.
package outbound

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
)

// TB is the part of *testing.T the recorder uses. testing.TB satisfies it.
type TB interface {
	Helper()
	Cleanup(func())
	Errorf(format string, args ...any)
}

// Request is one outbound request as the recorder saw it.
type Request struct {
	Method string
	URL    string
	Header http.Header
}

// ErrBlocked is the error a blocked request gets: one to Silo or one carrying
// a Silo credential. The request is never sent.
var ErrBlocked = errors.New("outbound: request blocked because it goes to Silo or carries a Silo credential")

// Recorder is an http.RoundTripper that records every request, blocks and
// reports the ones Cue must never send, and passes the rest to the transport
// it replaced.
type Recorder struct {
	// SiloURL is the base URL of the fake Silo server. A request to it fails
	// the test, whichever transport sends it.
	SiloURL string

	next     http.RoundTripper
	siloHost string

	mu         sync.Mutex
	requests   []Request
	violations []string
}

// Install replaces http.DefaultTransport with a new Recorder and starts the
// fake Silo server. When the test ends, it restores the old transport, stops
// the server and fails the test for every blocked request and every request
// that reached the fake Silo server. Tests that call Install must not run in
// parallel, because http.DefaultTransport is shared.
func Install(t TB) *Recorder {
	t.Helper()
	var siloHits atomic.Int64
	silo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		siloHits.Add(1)
		http.Error(w, "Cue must not call Silo", http.StatusForbidden)
	}))
	u, _ := url.Parse(silo.URL)

	r := &Recorder{SiloURL: silo.URL, next: http.DefaultTransport, siloHost: u.Host}
	http.DefaultTransport = r
	t.Cleanup(func() {
		http.DefaultTransport = r.next
		silo.Close()
		for _, v := range r.Violations() {
			t.Errorf("outbound request recorder: %s", v)
		}
		if n := siloHits.Load(); n > 0 {
			t.Errorf("outbound request recorder: the fake Silo server got %d request(s)", n)
		}
	})
	return r
}

// RoundTrip records req, then blocks it or sends it on.
func (r *Recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	problems := r.check(req)
	r.mu.Lock()
	r.requests = append(r.requests, Request{Method: req.Method, URL: req.URL.String(), Header: req.Header.Clone()})
	for _, p := range problems {
		r.violations = append(r.violations, fmt.Sprintf("%s %s: %s", req.Method, req.URL.Redacted(), p))
	}
	r.mu.Unlock()
	if len(problems) > 0 {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, ErrBlocked
	}
	return r.next.RoundTrip(req)
}

// check lists why req must not be sent: it goes to Silo, or it carries a
// Silo API key (sent as "Bearer sa_…") or a header that picks a Silo profile.
func (r *Recorder) check(req *http.Request) []string {
	var out []string
	if req.URL.Host == r.siloHost {
		out = append(out, "request to the fake Silo server")
	}
	for _, v := range req.Header.Values("Authorization") {
		scheme, token, _ := strings.Cut(strings.TrimSpace(v), " ")
		if strings.EqualFold(scheme, "Bearer") && strings.HasPrefix(strings.TrimSpace(token), "sa_") {
			out = append(out, "carries a Silo API key (Bearer sa_…)")
		}
	}
	for _, h := range []string{"X-Profile-Id", "X-Profile-Token"} {
		if req.Header.Get(h) != "" {
			out = append(out, "carries the Silo header "+h)
		}
	}
	return out
}

// Requests returns every request recorded so far, blocked ones included.
func (r *Recorder) Requests() []Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Request(nil), r.requests...)
}

// Violations returns a line for each reason a request was blocked.
func (r *Recorder) Violations() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.violations...)
}
