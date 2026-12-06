package routes

import (
	"context"
	"testing"
	"time"

	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
)

const outcomesPath = "/v1/request-outcomes"

func outcomeBody(conv string, status int, state, problem string) map[string]any {
	b := map[string]any{"media_type": "movie", "tmdb_id": 438631, "silo_status": status}
	if conv != "" {
		b["conversation_id"] = conv
	}
	if state != "" {
		b["silo_state"] = state
	}
	if problem != "" {
		b["silo_problem_type"] = problem
	}
	return b
}

func TestOutcomeMapping(t *testing.T) {
	for _, c := range []struct {
		status        int
		state, prob   string
		outcome, want string
	}{
		{201, "pending", "", "waiting_for_approval", ""},
		{201, "approved", "", "requested", ""},
		{201, "processing", "", "requested", ""},
		{403, "", "permission_denied", "not_allowed", "requests_off"},
		{409, "", "conflict", "not_allowed", "already_requested"},
		{503, "", "dependency_unavailable", "not_allowed", "failed"},
	} {
		outcome, reason := Outcome(RequestOutcomeIn{SiloStatus: c.status, SiloState: c.state, SiloProblemType: c.prob})
		if outcome != c.outcome || reason != c.want {
			t.Errorf("%d %q %q = %s %q, want %s %q", c.status, c.state, c.prob, outcome, reason, c.outcome, c.want)
		}
	}

	h := newHarness(t)
	r := h.do("POST", outcomesPath, profileA, outcomeBody("", 201, "pending", ""))
	if r.status != 200 || r.body["outcome"] != "waiting_for_approval" || r.body["reply"] == "" {
		t.Fatalf("POST %s = %d %s, want 200 waiting_for_approval with a reply", outcomesPath, r.status, r.raw)
	}
	if _, ok := r.body["reason"]; ok {
		t.Fatalf("a created request has a reason: %s", r.raw)
	}
}

func TestOutcomeReasons(t *testing.T) {
	for _, c := range []struct {
		status int
		prob   string
		want   string
	}{
		{403, "permission_denied", "requests_off"},
		{409, "capability_disabled", "requests_off"},
		{409, "conflict", "already_requested"},
		{429, "rate_limited", "quota_exceeded"},
		{409, "", "failed"},
		{400, "validation_failed", "failed"},
		{503, "dependency_unavailable", "failed"},
		{403, "conflict", "failed"},
		{409, "https://silo.example/problems/conflict", "already_requested"},
	} {
		outcome, reason := Outcome(RequestOutcomeIn{SiloStatus: c.status, SiloProblemType: c.prob})
		if outcome != "not_allowed" || reason != c.want {
			t.Errorf("%d %q = %s %q, want not_allowed %q", c.status, c.prob, outcome, reason, c.want)
		}
	}

	h := newHarness(t)
	r := h.do("POST", outcomesPath, profileA, outcomeBody("", 429, "", "rate_limited"))
	if r.status != 200 || r.body["outcome"] != "not_allowed" || r.body["reason"] != "quota_exceeded" || r.body["reply"] == "" {
		t.Fatalf("POST %s = %d %s, want not_allowed quota_exceeded with a reply", outcomesPath, r.status, r.raw)
	}
}

func (h *harness) entry(who viewer) profilestore.Entry {
	h.t.Helper()
	s := profilestore.New(h.state)
	s.Now = func() time.Time { return h.now }
	e, err := s.Load(context.Background(), who.userID, who.profileID)
	if err != nil {
		h.t.Fatal(err)
	}
	return e
}

func TestOutcomeAddsReplyToConversation(t *testing.T) {
	h := newHarness(t)
	h.script(understandFunny)
	conv := h.askFunny(profileA, funnyAsk, "").body["conversation_id"].(string)

	r := h.do("POST", outcomesPath, profileA, outcomeBody(conv, 201, "approved", ""))
	if r.status != 200 || r.body["outcome"] != "requested" {
		t.Fatalf("POST %s = %d %s, want 200 requested", outcomesPath, r.status, r.raw)
	}
	e := h.entry(profileA)
	c := e.Conversation(conv)
	if c == nil || len(c.Turns) != 2 {
		t.Fatalf("conversation = %+v, want the ask's turn and one more", c)
	}
	if last := c.Turns[1]; last.Reply != r.body["reply"] {
		t.Fatalf("last turn reply = %q, want %q", last.Reply, r.body["reply"])
	}
}

func TestOutcomeWithoutUsableConversation(t *testing.T) {
	h := newHarness(t)
	h.script(understandFunny)
	conv := h.askFunny(profileA, funnyAsk, "").body["conversation_id"].(string)

	try := func(name string, who viewer, conv string) {
		t.Helper()
		before := h.state.Writes()
		r := h.do("POST", outcomesPath, who, outcomeBody(conv, 201, "pending", ""))
		if r.status != 200 || r.body["outcome"] != "waiting_for_approval" {
			t.Fatalf("%s: POST %s = %d %s, want 200 waiting_for_approval", name, outcomesPath, r.status, r.raw)
		}
		if got := h.state.Writes(); got != before {
			t.Fatalf("%s: %d writes, want none", name, got-before)
		}
	}
	try("missing", profileA, "")
	try("another profile's", profileB, conv)
	try("another account's", otherAccountA, conv)
	try("unknown", profileA, "no-such-conversation")
	h.now = h.now.Add(profilestore.ConversationIdle + time.Minute)
	try("expired", profileA, conv)
}

func TestOutcomeNeedsProfile(t *testing.T) {
	h := newHarness(t)
	wantError(t, h.do("POST", outcomesPath, accountNoProfl, outcomeBody("", 201, "pending", "")), 403, codeNoProfile)
	wantError(t, h.do("POST", outcomesPath, viewer{}, "not json"), 403, codeNoProfile)
}
