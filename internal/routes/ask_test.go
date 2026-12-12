package routes

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/couchnighthq/couchnight-cue/internal/ask"
	"github.com/couchnighthq/couchnight-cue/internal/modelclient"
	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
	"github.com/couchnighthq/couchnight-cue/internal/provider/fakeollama"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
	"github.com/couchnighthq/couchnight-cue/internal/testkit/outbound"
)

// viewer is who Silo says is asking: the headers Silo sets on a forwarded
// request. A zero profile means Silo verified no profile.
type viewer struct {
	userID    int
	profileID string
}

var (
	profileA       = viewer{userID: 7, profileID: "p1"}
	profileB       = viewer{userID: 7, profileID: "p2"}
	otherAccountA  = viewer{userID: 8, profileID: "p1"} // same profile id, another account
	accountNoProfl = viewer{userID: 7}
)

type harness struct {
	t      *testing.T
	router *Router
	rec    *outbound.Recorder
	holder *settings.Holder
	model  *fakeollama.Server
	state  *profilestore.FakeState
	now    time.Time
}

// newHarness builds Cue's routes the way main.go does, with the
// outbound-request recorder installed for the whole test. The model is a
// fake Ollama server, and Silo's instance state is an in-memory fake.
func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, router: &Router{}, holder: &settings.Holder{}, now: time.Date(2026, 12, 6, 20, 0, 0, 0, time.UTC)}
	h.rec = outbound.Install(t)
	h.model = fakeollama.New(fakeollama.Options{Models: []string{settings.DefaultModel}})
	t.Cleanup(h.model.Close)
	v, err := structpb.NewStruct(map[string]any{"address": h.model.URL})
	if err != nil {
		t.Fatal(err)
	}
	_ = h.holder.Configure(context.Background(), []*pluginv1.ConfigEntry{{Key: settings.EntryKey, Value: v}})
	h.state = profilestore.NewFakeState()
	profiles := profilestore.New(h.state)
	profiles.Now = func() time.Time { return h.now }
	RegisterAsk(h.router, AskDeps{
		Jobs:     ask.NewStore(func() time.Time { return h.now }),
		Settings: h.holder,
		Profiles: profiles,
		// http.DefaultClient sends through http.DefaultTransport, which the
		// recorder replaced, so every model request is recorded too.
		Model: modelclient.New(h.holder, http.DefaultClient),
	})
	RegisterPage(h.router)
	return h
}

type response struct {
	status int
	header map[string]string
	raw    string
	body   map[string]any
}

func (h *harness) do(method, path string, who viewer, body any) response {
	h.t.Helper()
	headers := map[string]string{}
	if who.userID > 0 {
		headers["X-Silo-User-Id"] = fmt.Sprint(who.userID)
		headers["X-Silo-User-Role"] = "user"
	}
	if who.profileID != "" {
		headers["X-Silo-Profile-Id"] = who.profileID
	}
	var raw []byte
	switch b := body.(type) {
	case nil:
	case string:
		raw = []byte(b)
	default:
		var err error
		if raw, err = json.Marshal(b); err != nil {
			h.t.Fatal(err)
		}
	}
	resp, err := h.router.Handle(context.Background(), &pluginv1.HandleHTTPRequest{
		Method: method, Path: path, Headers: headers, Body: raw, Query: &structpb.Struct{},
	})
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}
	out := response{status: int(resp.GetStatusCode()), header: resp.GetHeaders(), raw: string(resp.GetBody())}
	_ = json.Unmarshal(resp.GetBody(), &out.body)
	return out
}

func (h *harness) startAsk(who viewer, body any) string {
	h.t.Helper()
	r := h.do("POST", "/v1/asks", who, body)
	if r.status != 202 {
		h.t.Fatalf("POST /v1/asks = %d %s, want 202", r.status, r.raw)
	}
	id, _ := r.body["ask_id"].(string)
	if id == "" {
		h.t.Fatalf("POST /v1/asks body %s has no ask_id", r.raw)
	}
	return id
}

func wantError(t *testing.T, r response, status int, code string) {
	t.Helper()
	if r.status != status || r.body["error"] != code {
		t.Fatalf("got %d %s, want %d {\"error\":%q}", r.status, r.raw, status, code)
	}
	if r.header["Content-Type"] != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", r.header["Content-Type"])
	}
}

// steps returns the steps of a needs_steps poll.
func steps(t *testing.T, r response) []map[string]any {
	t.Helper()
	raw, _ := r.body["steps"].([]any)
	var out []map[string]any
	for _, s := range raw {
		out = append(out, s.(map[string]any))
	}
	return out
}

func incredibles(id string) map[string]any {
	return map[string]any{
		"item_id": id, "media_type": "movie", "title": "The Incredibles", "year": 2004,
		"runtime_minutes": 115, "rating": "PG", "poster_url": "/img/" + id + ".jpg",
		"genres": []string{"Animation"}, "overview": "A family of heroes.",
	}
}

func results(round int, rs ...map[string]any) map[string]any {
	return map[string]any{"round": round, "results": rs}
}

func found(stepID string, items ...map[string]any) map[string]any {
	if items == nil {
		items = []map[string]any{}
	}
	return map[string]any{"step_id": stepID, "ok": true, "items": items}
}

func TestExactTitleAskReturnsPlayCard(t *testing.T) {
	h := newHarness(t)
	id := h.startAsk(profileA, map[string]any{"text": "The Incredibles"})

	poll := h.do("GET", "/v1/asks/"+id, profileA, nil)
	if poll.status != 200 || poll.body["status"] != "needs_steps" || poll.body["round"] != float64(1) {
		t.Fatalf("first poll = %d %s, want 200 needs_steps round 1", poll.status, poll.raw)
	}
	st := steps(t, poll)
	if len(st) != 1 || st[0]["kind"] != "search_catalog" {
		t.Fatalf("steps = %v, want one search_catalog step", st)
	}
	if q := st[0]["params"].(map[string]any)["query"]; q != "The Incredibles" {
		t.Fatalf("query = %v, want The Incredibles", q)
	}

	post := h.do("POST", "/v1/asks/"+id+"/results", profileA, results(1, found(st[0]["step_id"].(string), incredibles("9"))))
	if post.status != 202 {
		t.Fatalf("POST results = %d %s, want 202", post.status, post.raw)
	}

	done := h.do("GET", "/v1/asks/"+id, profileA, nil)
	if done.status != 200 || done.body["status"] != "done" {
		t.Fatalf("last poll = %d %s, want done", done.status, done.raw)
	}
	if _, ok := done.body["steps"]; ok {
		t.Fatalf("done poll still has steps: %s", done.raw)
	}
	cards, _ := done.body["cards"].([]any)
	if len(cards) != 1 {
		t.Fatalf("cards = %v, want one", done.body["cards"])
	}
	card := cards[0].(map[string]any)
	want := map[string]any{
		"kind": "play", "item_id": "9", "media_type": "movie", "title": "The Incredibles", "year": float64(2004),
		"runtime_minutes": float64(115), "rating": "PG", "poster_url": "/img/9.jpg", "reason": "Found in your library.",
	}
	for k, v := range want {
		if card[k] != v {
			t.Errorf("card[%q] = %v, want %v", k, card[k], v)
		}
	}
	if done.body["reply"] == "" || done.body["conversation_id"] == "" {
		t.Fatalf("done poll has no reply or conversation_id: %s", done.raw)
	}
	if s, ok := done.body["suggestions"].([]any); !ok || len(s) != 0 {
		t.Fatalf("suggestions = %v, want an empty list", done.body["suggestions"])
	}
}

// TestOtherProfileGetsAskExpired runs the same calls as
// TestExactTitleAskReturnsPlayCard as a different profile, and expects the
// opposite outcome.
func TestOtherProfileGetsAskExpired(t *testing.T) {
	h := newHarness(t)
	id := h.startAsk(profileA, map[string]any{"text": "The Incredibles"})
	st := steps(t, h.do("GET", "/v1/asks/"+id, profileA, nil))

	wantError(t, h.do("GET", "/v1/asks/"+id, profileB, nil), 404, "ask_expired")
	wantError(t, h.do("POST", "/v1/asks/"+id+"/results", profileB, results(1, found(st[0]["step_id"].(string), incredibles("9")))), 404, "ask_expired")

	// Profile B's attempt changed nothing: profile A still has its open round.
	if r := h.do("GET", "/v1/asks/"+id, profileA, nil); r.status != 200 || r.body["status"] != "needs_steps" {
		t.Fatalf("profile A poll = %d %s, want needs_steps", r.status, r.raw)
	}
}

func TestSameProfileIDOtherAccountGetsAskExpired(t *testing.T) {
	h := newHarness(t)
	id := h.startAsk(profileA, map[string]any{"text": "The Incredibles"})
	st := steps(t, h.do("GET", "/v1/asks/"+id, profileA, nil))

	wantError(t, h.do("GET", "/v1/asks/"+id, otherAccountA, nil), 404, "ask_expired")
	wantError(t, h.do("POST", "/v1/asks/"+id+"/results", otherAccountA, results(1, found(st[0]["step_id"].(string)))), 404, "ask_expired")
	if r := h.do("GET", "/v1/asks/"+id, profileA, nil); r.body["status"] != "needs_steps" {
		t.Fatalf("profile A poll = %s, want needs_steps", r.raw)
	}
}

func TestNoProfileHeader(t *testing.T) {
	h := newHarness(t)
	id := h.startAsk(profileA, map[string]any{"text": "Up"})

	for _, who := range []viewer{accountNoProfl, {}} {
		wantError(t, h.do("POST", "/v1/asks", who, map[string]any{"text": "Up"}), 403, "no_profile")
		// no_profile comes before the body is read, so a bad body gets it too.
		wantError(t, h.do("POST", "/v1/asks", who, "{not json"), 403, "no_profile")
		wantError(t, h.do("GET", "/v1/asks/"+id, who, nil), 403, "no_profile")
		wantError(t, h.do("POST", "/v1/asks/"+id+"/results", who, results(1)), 403, "no_profile")
	}
}

func TestOldRoundGetsWrongRound(t *testing.T) {
	h := newHarness(t)
	id := h.startAsk(profileA, map[string]any{"text": "The Incredibles"})
	st := steps(t, h.do("GET", "/v1/asks/"+id, profileA, nil))
	body := results(1, found(st[0]["step_id"].(string), incredibles("9")))

	wantError(t, h.do("POST", "/v1/asks/"+id+"/results", profileA, results(2, found(st[0]["step_id"].(string)))), 409, "wrong_round")
	wantError(t, h.do("POST", "/v1/asks/"+id+"/results", profileA, results(0, found(st[0]["step_id"].(string)))), 409, "wrong_round")

	if r := h.do("POST", "/v1/asks/"+id+"/results", profileA, body); r.status != 202 {
		t.Fatalf("first post = %d %s, want 202", r.status, r.raw)
	}
	wantError(t, h.do("POST", "/v1/asks/"+id+"/results", profileA, body), 409, "wrong_round")

	// An ask that ended at once ("play" alone) has no round to answer.
	empty := h.startAsk(profileA, map[string]any{"text": "play"})
	wantError(t, h.do("POST", "/v1/asks/"+empty+"/results", profileA, results(1)), 409, "wrong_round")
}

func TestBadAskBody(t *testing.T) {
	h := newHarness(t)
	for name, body := range map[string]any{
		"malformed JSON":  "{not json",
		"no text":         map[string]any{},
		"empty text":      map[string]any{"text": ""},
		"only spaces":     map[string]any{"text": "   "},
		"text not string": map[string]any{"text": 5},
		"501 characters":  map[string]any{"text": strings.Repeat("é", ask.MaxTextRunes+1)},
	} {
		r := h.do("POST", "/v1/asks", profileA, body)
		if r.status != 400 {
			t.Errorf("%s: status %d %s, want 400", name, r.status, r.raw)
		}
		if _, hasCode := r.body["error"]; hasCode {
			t.Errorf("%s: body %s carries an error code, want none", name, r.raw)
		}
	}
	if r := h.do("POST", "/v1/asks", profileA, map[string]any{"text": strings.Repeat("é", ask.MaxTextRunes)}); r.status != 202 {
		t.Fatalf("500 characters: status %d %s, want 202", r.status, r.raw)
	}

	id := h.startAsk(profileA, map[string]any{"text": "Up"})
	if r := h.do("POST", "/v1/asks/"+id+"/results", profileA, "{not json"); r.status != 400 {
		t.Fatalf("malformed results: status %d %s, want 400", r.status, r.raw)
	}
}

func TestUnknownAskPaths(t *testing.T) {
	h := newHarness(t)
	id := h.startAsk(profileA, map[string]any{"text": "Up"})
	for _, c := range []struct{ method, path string }{
		{"GET", "/v1/asks"},
		{"GET", "/v1/asks/"},
		{"GET", "/v1/asks/" + id + "/extra"},
		{"GET", "/v1/asks/" + id + "/results"},
		{"POST", "/v1/asks/" + id},
		{"POST", "/v1/asks/" + id + "/results/extra"},
		{"POST", "/v1/asks//results"},
	} {
		r := h.do(c.method, c.path, profileA, nil)
		want := NotFound()
		if r.status != 404 || r.raw != string(want.GetBody()) {
			t.Errorf("%s %s = %d %s, want the router's 404 %s", c.method, c.path, r.status, r.raw, want.GetBody())
		}
	}
}

func TestFailedStepEndsAskFailed(t *testing.T) {
	const retry = "I couldn't search your library just now. Try again."
	cases := map[string]func(st []map[string]any) map[string]any{
		"silo_error": func(st []map[string]any) map[string]any {
			return results(1, map[string]any{"step_id": st[0]["step_id"], "ok": false, "error": "silo_error"},
				map[string]any{"step_id": st[1]["step_id"], "ok": false, "error": "unsupported_step"})
		},
		"missing": func([]map[string]any) map[string]any { return results(1) },
		"one missing, one failed": func(st []map[string]any) map[string]any {
			return results(1, map[string]any{"step_id": st[1]["step_id"], "ok": false, "error": "silo_error"})
		},
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			id := h.startAsk(profileA, map[string]any{"text": "play The Incredibles"})
			st := steps(t, h.do("GET", "/v1/asks/"+id, profileA, nil))
			if r := h.do("POST", "/v1/asks/"+id+"/results", profileA, body(st)); r.status != 202 {
				t.Fatalf("POST results = %d %s", r.status, r.raw)
			}
			r := h.do("GET", "/v1/asks/"+id, profileA, nil)
			if r.status != 200 || r.body["status"] != "failed" || r.body["reply"] != retry {
				t.Fatalf("poll = %d %s, want failed with %q", r.status, r.raw, retry)
			}
			if _, hasCode := r.body["error"]; hasCode {
				t.Fatalf("failed poll carries an error code: %s", r.raw)
			}
		})
	}
}

func TestUnknownStepResultIgnored(t *testing.T) {
	h := newHarness(t)
	id := h.startAsk(profileA, map[string]any{"text": "The Incredibles"})
	st := steps(t, h.do("GET", "/v1/asks/"+id, profileA, nil))
	post := h.do("POST", "/v1/asks/"+id+"/results", profileA, results(1,
		found("not-asked", incredibles("evil")),
		found(st[0]["step_id"].(string), incredibles("9")),
	))
	if post.status != 202 {
		t.Fatalf("POST results = %d %s", post.status, post.raw)
	}
	r := h.do("GET", "/v1/asks/"+id, profileA, nil)
	cards, _ := r.body["cards"].([]any)
	if r.body["status"] != "done" || len(cards) != 1 || cards[0].(map[string]any)["item_id"] != "9" {
		t.Fatalf("poll = %s, want done with only item 9", r.raw)
	}

	// A result for an unknown step alone counts as no search result.
	id = h.startAsk(profileA, map[string]any{"text": "The Incredibles"})
	h.do("POST", "/v1/asks/"+id+"/results", profileA, results(1, found("not-asked", incredibles("evil"))))
	if r := h.do("GET", "/v1/asks/"+id, profileA, nil); r.body["status"] != "failed" {
		t.Fatalf("poll = %s, want failed", r.raw)
	}
}

func TestConversationIDEcho(t *testing.T) {
	h := newHarness(t)
	a := h.do("GET", "/v1/asks/"+h.startAsk(profileA, map[string]any{"text": "Up"}), profileA, nil)
	b := h.do("GET", "/v1/asks/"+h.startAsk(profileA, map[string]any{"text": "Up"}), profileA, nil)
	idA, _ := a.body["conversation_id"].(string)
	idB, _ := b.body["conversation_id"].(string)
	if idA == "" || idB == "" || idA == idB {
		t.Fatalf("new conversation ids %q and %q, want two different non-empty ids", idA, idB)
	}

	// A conversation_id the profile does not hold starts a new conversation
	// with a new id (issue #4 decision 11).
	given := h.do("GET", "/v1/asks/"+h.startAsk(profileA, map[string]any{"text": "Up", "conversation_id": "conv-123"}), profileA, nil)
	if id, _ := given.body["conversation_id"].(string); id == "" || id == "conv-123" {
		t.Fatalf("conversation_id = %v, want a new id", given.body["conversation_id"])
	}
}

func TestEmptyQueryAsksForTitle(t *testing.T) {
	h := newHarness(t)
	for _, text := range []string{"play", "Watch", "put on", `"play"`} {
		r := h.do("GET", "/v1/asks/"+h.startAsk(profileA, map[string]any{"text": text}), profileA, nil)
		if r.body["status"] != "done" || r.body["reply"] != "Which title should I play?" {
			t.Fatalf("%q: poll = %s, want done with the which-title reply", text, r.raw)
		}
		if _, ok := r.body["steps"]; ok {
			t.Fatalf("%q: poll has steps: %s", text, r.raw)
		}
		if cards, ok := r.body["cards"].([]any); !ok || len(cards) != 0 {
			t.Fatalf("%q: cards = %v, want an empty list", text, r.body["cards"])
		}
	}

	r := h.do("GET", "/v1/asks/"+h.startAsk(profileA, map[string]any{"text": "play The Incredibles"}), profileA, nil)
	st := steps(t, r)
	if len(st) != 2 {
		t.Fatalf("steps = %v, want two searches", st)
	}
	q0 := st[0]["params"].(map[string]any)["query"]
	q1 := st[1]["params"].(map[string]any)["query"]
	if q0 != "The Incredibles" || q1 != "play The Incredibles" || st[0]["step_id"] == st[1]["step_id"] {
		t.Fatalf("queries %v and %v, want the title then the whole text, with different step ids", q0, q1)
	}
}

func TestStatusProviderReady(t *testing.T) {
	h := newHarness(t)
	for _, who := range []viewer{profileA, accountNoProfl} {
		r := h.do("GET", "/v1/status", who, nil)
		if r.status != 200 || r.body["provider_ready"] != true {
			t.Fatalf("fresh install status = %d %s, want provider_ready true", r.status, r.raw)
		}
	}

	entry := func(m map[string]any) *pluginv1.ConfigEntry {
		v, err := structpb.NewStruct(m)
		if err != nil {
			t.Fatal(err)
		}
		return &pluginv1.ConfigEntry{Key: settings.EntryKey, Value: v}
	}
	_ = h.holder.Configure(context.Background(), []*pluginv1.ConfigEntry{entry(map[string]any{"address": ""})})
	if r := h.do("GET", "/v1/status", accountNoProfl, nil); r.body["provider_ready"] != false {
		t.Fatalf("blank address: status %s, want provider_ready false", r.raw)
	}
	_ = h.holder.Configure(context.Background(), []*pluginv1.ConfigEntry{entry(map[string]any{"address": "http://ollama:11434"})})
	if r := h.do("GET", "/v1/status", profileA, nil); r.body["provider_ready"] != true {
		t.Fatalf("saved address: status %s, want provider_ready true", r.raw)
	}
}

// TestRoutesMakeNoSiloRequests runs a full ask through every route. The
// recorder fails the test on a request to the fake Silo server or one
// carrying a Silo credential; this test also checks Cue sent no request at all.
func TestRoutesMakeNoSiloRequests(t *testing.T) {
	h := newHarness(t)
	h.do("GET", "/", profileA, nil)
	h.do("GET", "/v1/status", profileA, nil)
	id := h.startAsk(profileA, map[string]any{"text": "play The Incredibles"})
	st := steps(t, h.do("GET", "/v1/asks/"+id, profileA, nil))
	h.do("POST", "/v1/asks/"+id+"/results", profileA, results(1,
		found(st[0]["step_id"].(string), incredibles("9")),
		found(st[1]["step_id"].(string)),
	))
	if r := h.do("GET", "/v1/asks/"+id, profileA, nil); r.body["status"] != "done" {
		t.Fatalf("poll = %s, want done", r.raw)
	}
	if got := h.rec.Requests(); len(got) != 0 {
		t.Fatalf("Cue sent %d outbound requests, want none: %v", len(got), got)
	}
}

func TestAskExpiresAfterTenMinutes(t *testing.T) {
	h := newHarness(t)
	id := h.startAsk(profileA, map[string]any{"text": "Up"})
	h.now = h.now.Add(11 * time.Minute)
	wantError(t, h.do("GET", "/v1/asks/"+id, profileA, nil), 404, "ask_expired")
	wantError(t, h.do("GET", "/v1/asks/0123456789abcdef0123456789abcdef", profileA, nil), 404, "ask_expired")
}
