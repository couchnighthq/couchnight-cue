// Package admin holds Cue's one admin route: the list of the provider's chat
// models.
//
// CouchNight web's plugin settings form calls it to fill the Model dropdown
// (couchnighthq/couchnight-web#10): the manifest marks the model property in
// the settings schema with "x-couchnight-options-route": "/v1/admin/models".
// The owner saves the model with the form's own Save; Cue never writes
// settings itself.
//
// Route, under /api/v2/plugin-content/plugins/{installation_id}:
//
//	GET /v1/admin/models  the provider's chat models (OptionsResponse)
//
// Silo lets only admins reach this route; the handler also refuses a caller
// whose X-Silo-User-Role header is not "admin".
package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/couchnighthq/couchnight-cue/internal/routes"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// PathModels is the route path, as Silo forwards it.
const PathModels = "/v1/admin/models"

// Silo stops waiting for a plugin route after 10 seconds (silo-server
// internal/pluginhost/handshake.go:26). Cue stops listing models at 8, so its
// own answer reaches the owner first.
const listBudget = 8 * time.Second

// Handler answers the admin models route.
type Handler struct {
	holder *settings.Holder
	client *http.Client
}

// New returns a Handler. h holds the running settings; client sends every
// provider request (nil means http.DefaultClient), the same client main.go
// gives the configuration check.
func New(h *settings.Holder, client *http.Client) *Handler {
	return &Handler{holder: h, client: client}
}

// Routes registers the route on r.
func (a *Handler) Routes(r *routes.Router) {
	r.Register(http.MethodGet, PathModels, adminOnly(a.models))
}

// adminOnly answers 403 {"error":"admin_only"} unless Silo marked the caller
// as an admin.
func adminOnly(next routes.Handler) routes.Handler {
	return func(ctx context.Context, req *pluginv1.HandleHTTPRequest) *pluginv1.HandleHTTPResponse {
		if header(req, "X-Silo-User-Role") != "admin" {
			return jsonError(http.StatusForbidden, "admin_only")
		}
		return next(ctx, req)
	}
}

// header returns a request header, matching its name in any letter case.
func header(req *pluginv1.HandleHTTPRequest, name string) string {
	for k, v := range req.GetHeaders() {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

func jsonResponse(status int, v any) *pluginv1.HandleHTTPResponse {
	body, err := json.Marshal(v)
	if err != nil {
		return jsonError(http.StatusInternalServerError, "encode_failed")
	}
	return &pluginv1.HandleHTTPResponse{
		StatusCode: int32(status),
		Headers:    map[string]string{"Content-Type": "application/json", "Cache-Control": "no-store"},
		Body:       body,
	}
}

func jsonError(status int, code string) *pluginv1.HandleHTTPResponse {
	return jsonResponse(status, map[string]string{"error": code})
}
