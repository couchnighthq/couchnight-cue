package routes

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
)

// The request outcome route. The app calls Silo's createRequest itself,
// with its own signed-in session, after the person presses Request on a
// card. It then posts Silo's answer here, and Cue turns it into an outcome
// and one chat line. Cue calls neither Silo nor the model for it. A client
// that reports a false answer changes only its own chat line: Silo still
// decides the real request.

const requestOutcomesPath = "/v1/request-outcomes"

// Outcomes.
const (
	OutcomeRequested  = "requested"
	OutcomeWaiting    = "waiting_for_approval"
	OutcomeNotAllowed = "not_allowed"
)

// Reasons for a not_allowed outcome.
const (
	ReasonRequestsOff      = "requests_off"
	ReasonAlreadyRequested = "already_requested"
	ReasonQuotaExceeded    = "quota_exceeded"
	ReasonFailed           = "failed"
)

// outcomeSaveTimeout is the limit on adding the reply to the conversation.
const outcomeSaveTimeout = 5 * time.Second

// RequestOutcomeIn is the body of POST /v1/request-outcomes: what Silo's
// createRequest answered the app.
type RequestOutcomeIn struct {
	ConversationID  string `json:"conversation_id"`
	MediaType       string `json:"media_type"`                  // movie | series
	TMDBID          int    `json:"tmdb_id"`                     // the title's id in TMDB, the movie and TV database Silo uses
	SiloStatus      int    `json:"silo_status"`                 // HTTP status createRequest answered
	SiloState       string `json:"silo_state,omitempty"`        // MediaRequest.state on a 2xx
	SiloProblemType string `json:"silo_problem_type,omitempty"` // last segment of the error's Problem.type
}

// RequestOutcomeOut is the answer of POST /v1/request-outcomes.
type RequestOutcomeOut struct {
	Outcome string `json:"outcome"`          // requested | waiting_for_approval | not_allowed
	Reason  string `json:"reason,omitempty"` // requests_off | already_requested | quota_exceeded | failed
	Reply   string `json:"reply"`
}

// Outcome maps Silo's createRequest answer. A 2xx with state pending is
// waiting_for_approval; any other 2xx is requested. A refusal is
// not_allowed, with a reason from the status and the problem type:
//
//	403 permission_denied   -> requests_off (the profile may not request)
//	409 capability_disabled -> requests_off (requests are off server-wide)
//	409 conflict            -> already_requested
//	429 rate_limited        -> quota_exceeded
//	anything else           -> failed
//
// Silo answers 409 conflict also for a title already in the library. Cue
// never offers a Request card for one, so the conflict nearly always means
// someone requested the title in between.
func Outcome(in RequestOutcomeIn) (outcome, reason string) {
	if in.SiloStatus >= 200 && in.SiloStatus < 300 {
		if in.SiloState == "pending" {
			return OutcomeWaiting, ""
		}
		return OutcomeRequested, ""
	}
	problem := in.SiloProblemType
	if i := strings.LastIndex(problem, "/"); i >= 0 {
		problem = problem[i+1:]
	}
	switch {
	case in.SiloStatus == 403 && problem == "permission_denied",
		in.SiloStatus == 409 && problem == "capability_disabled":
		return OutcomeNotAllowed, ReasonRequestsOff
	case in.SiloStatus == 409 && problem == "conflict":
		return OutcomeNotAllowed, ReasonAlreadyRequested
	case in.SiloStatus == 429 && problem == "rate_limited":
		return OutcomeNotAllowed, ReasonQuotaExceeded
	}
	return OutcomeNotAllowed, ReasonFailed
}

// outcomeReply is the chat line for an outcome. It names no title, because
// the body carries none.
func outcomeReply(outcome, reason string) string {
	switch outcome {
	case OutcomeWaiting:
		return "Sent. It's waiting for approval."
	case OutcomeRequested:
		return "Sent. It's been requested."
	}
	switch reason {
	case ReasonRequestsOff:
		return "Requests are off for this profile."
	case ReasonAlreadyRequested:
		return "That title has already been requested."
	case ReasonQuotaExceeded:
		return "You've used up your requests for now."
	}
	return "The request didn't go through. Try again later."
}

type outcomeHandler struct {
	profiles *profilestore.Store
}

// handle answers POST /v1/request-outcomes. The profile comes only from
// Silo's headers. The reply is added as one turn to the conversation only
// when the profile's entry holds conversation_id; a missing, expired or
// unknown id, or one of another profile, gets the answer and no write.
func (h *outcomeHandler) handle(ctx context.Context, req *pluginv1.HandleHTTPRequest) *pluginv1.HandleHTTPResponse {
	o, ok := owner(req)
	if !ok {
		return errorResponse(403, codeNoProfile)
	}
	var in RequestOutcomeIn
	if err := json.Unmarshal(req.GetBody(), &in); err != nil {
		return badRequest("the body must be JSON with silo_status")
	}
	outcome, reason := Outcome(in)
	out := RequestOutcomeOut{Outcome: outcome, Reason: reason, Reply: outcomeReply(outcome, reason)}

	if in.ConversationID != "" && h.profiles != nil {
		ctx, cancel := context.WithTimeout(ctx, outcomeSaveTimeout)
		defer cancel()
		// Load first, so an id the entry does not hold causes no write.
		if e, err := h.profiles.Load(ctx, o.UserID, o.ProfileID); err == nil && e.Conversation(in.ConversationID) != nil {
			turn := profilestore.Turn{At: h.profiles.Now(), Reply: out.Reply, Cards: []profilestore.CardRef{}}
			// A failed save still answers: the app shows the outcome either way.
			_ = h.profiles.Update(ctx, o.UserID, o.ProfileID, func(e *profilestore.Entry) {
				if e.Conversation(in.ConversationID) != nil {
					e.AddTurn(in.ConversationID, turn)
				}
			})
		}
	}
	return jsonResponse(200, out)
}
