// Package admin holds Cue's model page and the two admin routes behind it.
//
// The owner opens the page from Silo's admin menu ("Cue model"). It lists
// the provider's chat models, saves the one the owner picks into Silo's
// "model" settings entry, and shows the four configuration checks (see
// internal/check) for the new model.
//
// Routes, under /api/v2/plugin-content/plugins/{installation_id}:
//
//	GET /v1/admin/models  the provider's chat models (ModelsResponse)
//	PUT /v1/admin/model   save the model and run the checks (SaveModelRequest)
//	GET /admin/model/     the page
//
// Silo lets only admins reach these routes; every handler also refuses a
// caller whose X-Silo-User-Role header is not "admin".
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

// The route paths, as Silo forwards them.
const (
	PathModels = "/v1/admin/models"
	PathModel  = "/v1/admin/model"
	PathPage   = "/admin/model/"
)

// Silo stops waiting for a plugin route after 10 seconds (silo-server
// internal/pluginhost/handshake.go:26). Cue stops listing models, and stops
// the checks after a save, at 8, so its own answer reaches the owner first.
const listBudget, checkBudget = 8 * time.Second, 8 * time.Second

// ConfigWriter is the one plugin host call this package makes: it stores a
// Silo settings entry for Cue. main.go passes the plugin host; tests pass a
// recorder.
type ConfigWriter interface {
	SetGlobalConfigEntry(ctx context.Context, key string, value map[string]any) error
}

// Handler answers the model page and its routes.
type Handler struct {
	holder *settings.Holder
	writer ConfigWriter
	client *http.Client
}

// New returns a Handler. h holds the running settings; w stores the saved
// model in Silo; client sends every provider request (nil means
// http.DefaultClient), the same client main.go gives the configuration check.
func New(h *settings.Holder, w ConfigWriter, client *http.Client) *Handler {
	return &Handler{holder: h, writer: w, client: client}
}

// Routes registers the three routes on r.
func (a *Handler) Routes(r *routes.Router) {
	r.Register(http.MethodGet, PathModels, adminOnly(a.models))
	r.Register(http.MethodPut, PathModel, adminOnly(a.save))
	r.Register(http.MethodGet, PathPage, adminOnly(a.page))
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
