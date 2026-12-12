package routes

import (
	"context"
	"encoding/json"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
)

// named returns a handler that answers with its name and the path it got.
func named(name string) Handler {
	return func(_ context.Context, req *pluginv1.HandleHTTPRequest) *pluginv1.HandleHTTPResponse {
		return &pluginv1.HandleHTTPResponse{StatusCode: 200, Body: []byte(name + " " + req.GetPath())}
	}
}

func TestRouterDispatchesAndNotFound(t *testing.T) {
	var r Router
	r.Register("GET", "/v1/admin/models", named("models"))
	r.Register("GET", "/v1/asks/*", named("asks"))
	r.Register("GET", "/v1/asks/x", named("exact-x"))
	r.Register("GET", "/v1/*", named("v1"))

	cases := []struct {
		method, path string
		want         string
	}{
		{"GET", "/v1/admin/models", "models /v1/admin/models"},
		{"GET", "/v1/asks/abc", "asks /v1/asks/abc"},
		{"GET", "/v1/asks", "asks /v1/asks"},
		{"GET", "/v1/asks/x", "exact-x /v1/asks/x"},
		{"GET", "/v1/other", "v1 /v1/other"},
	}
	for _, c := range cases {
		resp, err := r.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: c.method, Path: c.path})
		if err != nil {
			t.Fatalf("%s %s: error %v", c.method, c.path, err)
		}
		if resp.GetStatusCode() != 200 || string(resp.GetBody()) != c.want {
			t.Fatalf("%s %s = %d %q, want 200 %q", c.method, c.path, resp.GetStatusCode(), resp.GetBody(), c.want)
		}
	}

	for _, c := range []struct{ method, path string }{
		{"GET", "/nothing"},
		{"POST", "/v1/admin/models"},
		{"GET", "/v1/askszzz/1"},
	} {
		resp, err := r.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: c.method, Path: c.path})
		if err != nil {
			t.Fatalf("%s %s: error %v", c.method, c.path, err)
		}
		if c.path == "/v1/askszzz/1" {
			// "/v1/*" still matches this path, so only check it is not the asks handler.
			if string(resp.GetBody()) != "v1 /v1/askszzz/1" {
				t.Fatalf("%s %s reached %q, want the /v1/* handler", c.method, c.path, resp.GetBody())
			}
			continue
		}
		if resp.GetStatusCode() != 404 {
			t.Fatalf("%s %s status = %d, want 404", c.method, c.path, resp.GetStatusCode())
		}
		if ct := resp.GetHeaders()["Content-Type"]; ct != "application/json" {
			t.Fatalf("404 Content-Type = %q, want application/json", ct)
		}
		var body map[string]string
		if err := json.Unmarshal(resp.GetBody(), &body); err != nil || body["error"] != "not_found" {
			t.Fatalf("404 body = %q, want {\"error\":\"not_found\"}", resp.GetBody())
		}
	}

	// An empty router answers 404 to everything.
	var empty Router
	resp, _ := empty.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/"})
	if resp.GetStatusCode() != 404 {
		t.Fatalf("empty router status = %d, want 404", resp.GetStatusCode())
	}
}
