// Package routes holds Cue's web routes: the HTTP requests Silo forwards to
// Cue under /api/v2/plugin-content/plugins/{installation_id}/.
//
// Silo picks which plugin gets a request; this Router then picks the handler
// inside Cue. Later changes add their routes with Register. A request that
// matches no route gets a 404 with a JSON body.
package routes

import (
	"context"
	"strings"
	"sync"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
)

// Handler answers one forwarded request. req.Path is the full request path.
type Handler func(ctx context.Context, req *pluginv1.HandleHTTPRequest) *pluginv1.HandleHTTPResponse

// prefixRoute is a route registered with a path ending in "/*".
type prefixRoute struct {
	method string
	prefix string // the path without "/*", such as "/v1/asks"
	h      Handler
}

// Router is Cue's HttpRoutes service. The zero value is an empty router that
// answers 404 to every request. It is safe for concurrent use.
type Router struct {
	pluginv1.UnimplementedHttpRoutesServer

	mu       sync.RWMutex
	exact    map[string]Handler // key: method + " " + path
	prefixes []prefixRoute
}

// Register adds a handler for method and path. path is either exact, such as
// "/v1/admin/models", or ends in "/*", such as "/v1/asks/*". A "/*" path
// matches the prefix itself ("/v1/asks") and anything below it
// ("/v1/asks/abc"), but not "/v1/askszzz". The handler gets the full request
// path. An exact path wins over a prefix, and the longer prefix wins, as in
// Silo (silo-server internal/plugins/http_proxy.go:315-341). Registering the
// same method and path again replaces the handler.
func (r *Router) Register(method, path string, h Handler) {
	method = strings.ToUpper(method)
	r.mu.Lock()
	defer r.mu.Unlock()
	if prefix, ok := strings.CutSuffix(path, "/*"); ok {
		for i, p := range r.prefixes {
			if p.method == method && p.prefix == prefix {
				r.prefixes[i].h = h
				return
			}
		}
		r.prefixes = append(r.prefixes, prefixRoute{method: method, prefix: prefix, h: h})
		return
	}
	if r.exact == nil {
		r.exact = map[string]Handler{}
	}
	r.exact[method+" "+path] = h
}

// Handle answers a request Silo forwards to Cue.
func (r *Router) Handle(ctx context.Context, req *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	if h := r.match(strings.ToUpper(req.GetMethod()), req.GetPath()); h != nil {
		return h(ctx, req), nil
	}
	return NotFound(), nil
}

func (r *Router) match(method, path string) Handler {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if h, ok := r.exact[method+" "+path]; ok {
		return h
	}
	var best Handler
	bestLen := -1
	for _, p := range r.prefixes {
		if p.method != method || len(p.prefix) <= bestLen {
			continue
		}
		if path == p.prefix || strings.HasPrefix(path, p.prefix+"/") {
			best, bestLen = p.h, len(p.prefix)
		}
	}
	return best
}

// NotFound is the answer to a request no route matches.
func NotFound() *pluginv1.HandleHTTPResponse {
	return &pluginv1.HandleHTTPResponse{
		StatusCode: 404,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       []byte(`{"error":"not_found"}`),
	}
}
