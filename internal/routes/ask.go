package routes

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/httproute"

	"github.com/couchnighthq/couchnight-cue/internal/ask"
	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// Error codes the apps read from {"error":"<code>"} (docs/routes.md).
const (
	codeNoProfile  = "no_profile"
	codeAskExpired = "ask_expired"
	codeWrongRound = "wrong_round"
)

const asksPath = "/v1/asks"

// AskDeps is what the ask routes need.
type AskDeps struct {
	// Jobs keeps the ask jobs in memory.
	Jobs *ask.Store
	// Settings are the running provider settings.
	Settings *settings.Holder
	// Profiles keeps each profile's memory and conversations. Nil means Cue
	// remembers nothing.
	Profiles *profilestore.Store
	// Model reads open asks and picks titles. Nil means open asks get the
	// word-search answer.
	Model ask.Model
}

// RegisterAsk adds the status, ask and request outcome routes to r:
// GET /v1/status, POST /v1/asks, GET /v1/asks/*, POST /v1/asks/* and
// POST /v1/request-outcomes (outcomes.go). The two "/*" routes
// split the ask id and "/results" from the path themselves and send any
// other path to the router's 404.
//
// Each ask handler takes the caller's account and profile only from Silo's
// X-Silo-User-Id and X-Silo-Profile-Id headers, and answers no_profile
// before reading the body when Silo verified no profile. Model work runs in
// the background, so every route answers at once.
func RegisterAsk(r *Router, d AskDeps) {
	h := &askHandlers{store: d.Jobs, settings: d.Settings, asker: &ask.Asker{
		Jobs: d.Jobs, Settings: d.Settings, Profiles: d.Profiles, Model: d.Model,
	}}
	r.Register("GET", "/v1/status", h.status)
	r.Register("POST", asksPath, h.create)
	r.Register("GET", asksPath+"/*", h.get)
	r.Register("POST", asksPath+"/*", h.results)
	r.Register("POST", requestOutcomesPath, (&outcomeHandler{profiles: d.Profiles}).handle)
}

type askHandlers struct {
	store    *ask.Store
	settings *settings.Holder
	asker    *ask.Asker
}

// owner returns who is asking, from Silo's headers only.
func owner(req *pluginv1.HandleHTTPRequest) (ask.Owner, bool) {
	v, ok := httproute.ViewerOf(req)
	if !ok || v.ProfileID == "" {
		return ask.Owner{}, false
	}
	return ask.Owner{UserID: v.UserID, ProfileID: v.ProfileID}, true
}

// status reports whether the settings name a provider, address and model.
// It needs no profile and calls no model.
func (h *askHandlers) status(context.Context, *pluginv1.HandleHTTPRequest) *pluginv1.HandleHTTPResponse {
	st := h.settings.Settings()
	ready := st.Provider != "" && st.Address != "" && st.Model != ""
	return jsonResponse(200, map[string]bool{"provider_ready": ready})
}

func (h *askHandlers) create(ctx context.Context, req *pluginv1.HandleHTTPRequest) *pluginv1.HandleHTTPResponse {
	o, ok := owner(req)
	if !ok {
		return errorResponse(403, codeNoProfile)
	}
	var body struct {
		Text           string `json:"text"`
		ConversationID string `json:"conversation_id"`
	}
	if err := json.Unmarshal(req.GetBody(), &body); err != nil {
		return badRequest("the body must be JSON with a text field")
	}
	job, err := h.asker.Start(ctx, o, body.Text, body.ConversationID)
	if err != nil {
		return badRequest(err.Error())
	}
	return jsonResponse(202, map[string]string{"ask_id": job.ID})
}

// askPath splits "/v1/asks/<id>" or "/v1/asks/<id>/results" into the id and
// the rest. It reports false for any other path.
func askPath(path string) (id, rest string, ok bool) {
	tail, found := strings.CutPrefix(path, asksPath+"/")
	if !found {
		return "", "", false
	}
	id, rest, _ = strings.Cut(tail, "/")
	if id == "" {
		return "", "", false
	}
	return id, rest, true
}

func (h *askHandlers) get(_ context.Context, req *pluginv1.HandleHTTPRequest) *pluginv1.HandleHTTPResponse {
	id, rest, ok := askPath(req.GetPath())
	if !ok || rest != "" {
		return NotFound()
	}
	o, ok := owner(req)
	if !ok {
		return errorResponse(403, codeNoProfile)
	}
	view, err := h.store.Get(o, id)
	if err != nil {
		return storeError(err)
	}
	return jsonResponse(200, view)
}

func (h *askHandlers) results(_ context.Context, req *pluginv1.HandleHTTPRequest) *pluginv1.HandleHTTPResponse {
	id, rest, ok := askPath(req.GetPath())
	if !ok || rest != "results" {
		return NotFound()
	}
	o, ok := owner(req)
	if !ok {
		return errorResponse(403, codeNoProfile)
	}
	var body struct {
		Round   int          `json:"round"`
		Results []ask.Result `json:"results"`
	}
	if err := json.Unmarshal(req.GetBody(), &body); err != nil {
		return badRequest("the body must be JSON with round and results")
	}
	if err := h.asker.SubmitResults(o, id, body.Round, body.Results); err != nil {
		return storeError(err)
	}
	return jsonResponse(202, struct{}{})
}

func storeError(err error) *pluginv1.HandleHTTPResponse {
	switch {
	case errors.Is(err, ask.ErrWrongRound):
		return errorResponse(409, codeWrongRound)
	default:
		return errorResponse(404, codeAskExpired)
	}
}

func jsonResponse(status int, v any) *pluginv1.HandleHTTPResponse {
	body, err := json.Marshal(v)
	if err != nil {
		status, body = 500, []byte(`{}`)
	}
	return &pluginv1.HandleHTTPResponse{
		StatusCode: int32(status),
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       body,
	}
}

// errorResponse answers with a contract error code: {"error":"<code>"}.
func errorResponse(status int, code string) *pluginv1.HandleHTTPResponse {
	return jsonResponse(status, map[string]string{"error": code})
}

// badRequest answers 400 with a message and no error code; the apps show
// their general error text for it.
func badRequest(message string) *pluginv1.HandleHTTPResponse {
	return jsonResponse(400, map[string]string{"message": message})
}
