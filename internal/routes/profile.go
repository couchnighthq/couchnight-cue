package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// Error codes of the profile settings routes (docs/routes.md).
const (
	codeBadBody       = "bad_body"
	codeBadChattiness = "bad_chattiness"
)

const profileSettingsPath = "/v1/profile/settings"

// profileStoreTimeout limits each read or write of the profile entry, so a
// stuck instance-state call answers before Silo's 10 second route limit.
const profileStoreTimeout = 5 * time.Second

// ProfileSettings is how Cue behaves for one profile, as GET and PUT answer
// it: always every field, with defaults filled in for anything not saved.
// Later behavior settings (personality, look) join as more fields.
type ProfileSettings struct {
	Chattiness string `json:"chattiness"`
}

// RegisterProfile adds GET and PUT /v1/profile/settings to r. Any signed-in
// profile reads and changes only its own settings: the account and profile
// come only from Silo's X-Silo-User-Id and X-Silo-Profile-Id headers. The
// settings live in the profile's entry in profiles, beside its memory.
//
// Errors: 403 no_profile, before the body is read; 400 bad_body when the
// body is not one JSON object or names an unknown field; 400 bad_chattiness
// for a chattiness other than "brief", "normal" or "chatty"; 503 with
// {"message"} and no code when the store fails.
func RegisterProfile(r *Router, profiles *profilestore.Store) {
	h := &profileHandlers{profiles: profiles}
	r.Register("GET", profileSettingsPath, h.get)
	r.Register("PUT", profileSettingsPath, h.put)
}

type profileHandlers struct {
	profiles *profilestore.Store
}

// settingsOf returns the settings saved in e, with the default for anything
// not saved or not known.
func settingsOf(e profilestore.Entry) ProfileSettings {
	c, ok := settings.ParseChattiness(e.Behavior.Chattiness)
	if !ok {
		c = settings.ChattinessNormal
	}
	return ProfileSettings{Chattiness: string(c)}
}

func (h *profileHandlers) get(ctx context.Context, req *pluginv1.HandleHTTPRequest) *pluginv1.HandleHTTPResponse {
	o, ok := owner(req)
	if !ok {
		return errorResponse(403, codeNoProfile)
	}
	ctx, cancel := context.WithTimeout(ctx, profileStoreTimeout)
	defer cancel()
	e, err := h.profiles.Load(ctx, o.UserID, o.ProfileID)
	if err != nil {
		return storeUnavailable()
	}
	return jsonResponse(200, settingsOf(e))
}

func (h *profileHandlers) put(ctx context.Context, req *pluginv1.HandleHTTPRequest) *pluginv1.HandleHTTPResponse {
	o, ok := owner(req)
	if !ok {
		return errorResponse(403, codeNoProfile)
	}
	chattiness, sent, code := decodeProfileSettings(req.GetBody())
	if code != "" {
		return errorResponse(400, code)
	}
	ctx, cancel := context.WithTimeout(ctx, profileStoreTimeout)
	defer cancel()
	if !sent {
		// Nothing to change: answer the current settings and write nothing.
		e, err := h.profiles.Load(ctx, o.UserID, o.ProfileID)
		if err != nil {
			return storeUnavailable()
		}
		return jsonResponse(200, settingsOf(e))
	}
	var saved profilestore.Entry
	err := h.profiles.Update(ctx, o.UserID, o.ProfileID, func(e *profilestore.Entry) {
		e.Behavior.Chattiness = string(chattiness)
		saved = *e
	})
	if err != nil {
		return storeUnavailable()
	}
	return jsonResponse(200, settingsOf(saved))
}

// decodeProfileSettings reads a PUT body. sent is false when the body names
// no chattiness or names it as null. code is the error code for a body Cue
// refuses, or "".
func decodeProfileSettings(body []byte) (c settings.Chattiness, sent bool, code string) {
	// A body that is not an object, such as null or [], is refused here:
	// decoding null into a struct would succeed and change nothing.
	if trimmed := bytes.TrimSpace(body); len(trimmed) == 0 || trimmed[0] != '{' {
		return "", false, codeBadBody
	}
	var in struct {
		Chattiness json.RawMessage `json:"chattiness"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return "", false, codeBadBody
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return "", false, codeBadBody // trailing data after the object
	}
	if len(in.Chattiness) == 0 || string(in.Chattiness) == "null" {
		return "", false, ""
	}
	var s string
	if err := json.Unmarshal(in.Chattiness, &s); err != nil {
		return "", false, codeBadChattiness
	}
	c, ok := settings.ParseChattiness(s)
	if !ok {
		return "", false, codeBadChattiness
	}
	return c, true, ""
}

// storeUnavailable answers a failed read or write of the profile entry: 503
// with a message and no error code, so the apps show their general error.
func storeUnavailable() *pluginv1.HandleHTTPResponse {
	return jsonResponse(503, map[string]string{"message": "Cue could not reach its saved settings. Try again in a moment."})
}
