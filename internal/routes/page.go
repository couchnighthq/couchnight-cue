package routes

import (
	"context"
	_ "embed"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
)

// pageHTML is the "What Cue can do" page. The manifest marks GET / as a user
// page, which makes Silo list Cue to every signed-in profile and makes the
// web show a "Cue" link in its sidebar. English only for now.
//
//go:embed page.html
var pageHTML []byte

// RegisterPage adds GET /, the "What Cue can do" page, to r.
func RegisterPage(r *Router) {
	r.Register("GET", "/", func(context.Context, *pluginv1.HandleHTTPRequest) *pluginv1.HandleHTTPResponse {
		return &pluginv1.HandleHTTPResponse{
			StatusCode: 200,
			Headers:    map[string]string{"Content-Type": "text/html; charset=utf-8"},
			Body:       pageHTML,
		}
	})
}
