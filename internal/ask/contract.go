// Package ask holds Cue's ask jobs: what a profile asked, the Silo lookups
// ("steps") Cue wants the app to run, the results the app posts back, and
// Cue's answer.
//
// Cue never calls Silo itself. The app runs each step with its own signed-in
// session, so Silo applies the profile's limits, and posts what Silo found.
// This package therefore imports no HTTP client and no Silo host client; a
// test in imports_test.go checks that.
//
// The JSON names below are the route contract the apps build against
// (docs/routes.md). Later changes add step kinds, not new shapes.
package ask

// Status is where an ask stands when the app polls it.
type Status string

const (
	// StatusThinking means Cue is still working. Unused until the model
	// writes answers.
	StatusThinking Status = "thinking"
	// StatusNeedsSteps means the app must run Steps and post the results.
	StatusNeedsSteps Status = "needs_steps"
	// StatusDone means Reply and Cards are the answer.
	StatusDone Status = "done"
	// StatusFailed means Cue could not answer; Reply says so.
	StatusFailed Status = "failed"
)

// Step kinds. Each names the Silo call the app makes for it.
const (
	// KindSearchCatalog asks the app to call Silo's queryCatalogItems with
	// params.query.
	KindSearchCatalog = "search_catalog"
)

// Card kinds.
const (
	// CardPlay is a library title the profile can play now.
	CardPlay = "play"
)

// Step is one Silo lookup Cue asks the app to run.
type Step struct {
	StepID string         `json:"step_id"`
	Kind   string         `json:"kind"`
	Params map[string]any `json:"params"`
}

// Result is what the app found for one step. OK false means the step failed
// (Error says why, for example silo_error or unsupported_step).
type Result struct {
	StepID     string `json:"step_id"`
	OK         bool   `json:"ok"`
	Items      []Item `json:"items,omitempty"`
	MayRequest *bool  `json:"may_request,omitempty"`
	Error      string `json:"error,omitempty"`
}

// Item is one title from a step result, copied by the app from Silo.
type Item struct {
	ItemID         string   `json:"item_id,omitempty"`
	TMDBID         int      `json:"tmdb_id,omitempty"`
	MediaType      string   `json:"media_type"`
	Title          string   `json:"title"`
	Year           int      `json:"year"`
	RuntimeMinutes int      `json:"runtime_minutes"`
	Rating         string   `json:"rating"`
	Genres         []string `json:"genres"`
	Overview       string   `json:"overview"`
	PosterURL      string   `json:"poster_url"`
	RequestState   string   `json:"request_state,omitempty"`
	// Requestable and NotRequestableReason come from a search_request_media
	// result: Silo says whether this profile may request the title now, and
	// if not, why (quota_exceeded, blocked, requests_disabled or
	// already_available). Nil means the app did not say.
	Requestable          *bool  `json:"requestable,omitempty"`
	NotRequestableReason string `json:"not_requestable_reason,omitempty"`
}

// Card is one title in Cue's answer.
type Card struct {
	Kind           string `json:"kind"`
	ItemID         string `json:"item_id,omitempty"`
	TMDBID         int    `json:"tmdb_id,omitempty"`
	MediaType      string `json:"media_type"`
	Title          string `json:"title"`
	Year           int    `json:"year"`
	RuntimeMinutes int    `json:"runtime_minutes"`
	Rating         string `json:"rating"`
	PosterURL      string `json:"poster_url"`
	Reason         string `json:"reason"`
	RequestState   string `json:"request_state,omitempty"`
}

// View is the answer to a poll (GET /v1/asks/{ask_id}). Round and Steps are
// set only while the status is needs_steps. Cards and Suggestions are never
// null in JSON.
type View struct {
	Status         Status   `json:"status"`
	Round          int      `json:"round,omitempty"`
	Steps          []Step   `json:"steps,omitempty"`
	ConversationID string   `json:"conversation_id"`
	Reply          string   `json:"reply"`
	Cards          []Card   `json:"cards"`
	Suggestions    []string `json:"suggestions"`
}
