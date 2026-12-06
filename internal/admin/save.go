package admin

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/couchnighthq/couchnight-cue/internal/check"
)

// maxModelLength is the longest model name Cue saves, in characters.
const maxModelLength = 200

// SaveModelRequest is the body of PUT /v1/admin/model. Model is trimmed and
// must then be 1 to 200 characters. It need not be on the provider's list,
// so a typed name works; the model check reports a name the provider lacks.
type SaveModelRequest struct {
	Model string `json:"model"`
}

// SaveModelResponse answers a successful save: the saved model and the four
// configuration checks for it, in order.
type SaveModelResponse struct {
	Model  string         `json:"model"`
	Checks []check.Result `json:"checks"`
}

// save answers PUT /v1/admin/model. It writes exactly {"model": m} to Silo's
// "model" settings entry, which holds nothing else, so the write cannot touch
// the API key or the address. Only after the write succeeds does Cue switch
// its running model, because Silo restarts a plugin only after the owner
// saves the settings form, not after the plugin's own write. It then runs the
// four checks within checkBudget.
//
// Pressing Check again on the page sends the same request. Silo skips a
// write that equals the stored entry, so only the checks run again.
//
// Errors: 400 bad_body, model_required or model_too_long; 502 save_failed.
func (a *Handler) save(ctx context.Context, req *pluginv1.HandleHTTPRequest) *pluginv1.HandleHTTPResponse {
	var body SaveModelRequest
	if err := json.Unmarshal(req.GetBody(), &body); err != nil {
		return jsonError(http.StatusBadRequest, "bad_body")
	}
	model := strings.TrimSpace(body.Model)
	switch {
	case model == "":
		return jsonError(http.StatusBadRequest, "model_required")
	case utf8.RuneCountInString(model) > maxModelLength:
		return jsonError(http.StatusBadRequest, "model_too_long")
	}

	if err := a.writer.SetGlobalConfigEntry(ctx, a.holder.Key(), map[string]any{"model": model}); err != nil {
		// The host's error stays in Cue's log; the owner sees the page's line.
		slog.WarnContext(ctx, "saving the model entry failed", "error", err)
		return jsonError(http.StatusBadGateway, "save_failed")
	}
	a.holder.SetModel(model)

	ctx, cancel := context.WithTimeout(ctx, checkBudget)
	defer cancel()
	report := check.Run(ctx, a.holder.Settings(), a.client)
	return jsonResponse(http.StatusOK, SaveModelResponse{Model: model, Checks: report.Results})
}
