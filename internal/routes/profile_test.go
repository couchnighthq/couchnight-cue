package routes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/couchnighthq/couchnight-cue/internal/ask"
	"github.com/couchnighthq/couchnight-cue/internal/modelclient"
	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
)

// The pick prompt's chattiness rules, as the model client words them.
const (
	briefRule  = "Keep each reason under 80 characters"
	normalRule = "Keep each reason under 160 characters"
)

// failingState is Silo's instance state with reads that fail while fail is
// set, as when Silo's store is down.
type failingState struct {
	*profilestore.FakeState
	fail atomic.Bool
}

func (s *failingState) Read(ctx context.Context, key string) ([]byte, int64, error) {
	if s.fail.Load() {
		return nil, 0, errors.New("instance state is down")
	}
	return s.FakeState.Read(ctx, key)
}

// newProfileHarness builds the test router as main.go does, with the
// profile settings routes added over the same instance state as the asks.
func newProfileHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.useState(h.state)
	return h
}

// useState registers the ask and profile settings routes again over st, the
// way main.go wires them: one profile store shared by both.
func (h *harness) useState(st profilestore.InstanceState) {
	profiles := profilestore.New(st)
	profiles.Now = func() time.Time { return h.now }
	RegisterAsk(h.router, AskDeps{
		Jobs:     ask.NewStore(func() time.Time { return h.now }),
		Settings: h.holder,
		Profiles: profiles,
		Model:    modelclient.New(h.holder, http.DefaultClient),
	})
	RegisterProfile(h.router, profiles)
}

func (h *harness) getSettings(who viewer) response {
	h.t.Helper()
	return h.do("GET", profileSettingsPath, who, nil)
}

func (h *harness) putSettings(who viewer, body any) response {
	h.t.Helper()
	return h.do("PUT", profileSettingsPath, who, body)
}

// wantSettings checks a 200 answer that is exactly {"chattiness": want}.
func wantSettings(t *testing.T, r response, want string) {
	t.Helper()
	if r.status != 200 || r.header["Content-Type"] != "application/json" {
		t.Fatalf("got %d %s (Content-Type %q), want 200 JSON", r.status, r.raw, r.header["Content-Type"])
	}
	if len(r.body) != 1 || r.body["chattiness"] != want {
		t.Fatalf("got %s, want {\"chattiness\":%q}", r.raw, want)
	}
}

// wantUnavailable checks a 503 that carries a message and no error code.
func wantUnavailable(t *testing.T, r response) {
	t.Helper()
	if r.status != 503 || r.body["message"] == nil || r.body["message"] == "" || r.body["error"] != nil {
		t.Fatalf("got %d %s, want 503 with a message and no error code", r.status, r.raw)
	}
}

// pickRules returns, for every pick request the model got after the
// before-th request, whether it carried the brief rule and the normal rule.
func (h *harness) pickRules(before int) (brief, normal bool) {
	h.t.Helper()
	picks := 0
	for _, c := range h.model.Chats()[before:] {
		if c.Tool != modelclient.ToolPick {
			continue
		}
		picks++
		brief = brief || strings.Contains(c.Body, briefRule)
		normal = normal || strings.Contains(c.Body, normalRule)
	}
	if picks == 0 {
		h.t.Fatal("the model got no pick request")
	}
	return brief, normal
}

func TestProfileSettingsDefaultNormal(t *testing.T) {
	h := newProfileHarness(t)
	wantSettings(t, h.getSettings(profileA), "normal")
	if h.state.Writes() != 0 || h.state.Keys() != 0 {
		t.Fatalf("GET wrote %d times and made %d keys, want nothing written", h.state.Writes(), h.state.Keys())
	}
}

func TestProfileSettingsSaveSurvivesRestart(t *testing.T) {
	h := newProfileHarness(t)
	wantSettings(t, h.putSettings(profileA, map[string]any{"chattiness": "brief"}), "brief")
	wantSettings(t, h.getSettings(profileA), "brief")

	// A restarted plugin builds a new router over the same instance state.
	h.router = &Router{}
	h.useState(h.state)
	wantSettings(t, h.getSettings(profileA), "brief")
}

func TestProfileSettingsStayWithProfile(t *testing.T) {
	h := newProfileHarness(t)
	wantSettings(t, h.putSettings(profileA, map[string]any{"chattiness": "brief"}), "brief")
	wantSettings(t, h.getSettings(profileB), "normal")
	wantSettings(t, h.getSettings(otherAccountA), "normal")

	wantSettings(t, h.putSettings(profileB, map[string]any{"chattiness": "chatty"}), "chatty")
	wantSettings(t, h.putSettings(otherAccountA, map[string]any{"chattiness": "normal"}), "normal")
	wantSettings(t, h.getSettings(profileA), "brief")
	wantSettings(t, h.getSettings(profileB), "chatty")
	wantSettings(t, h.getSettings(otherAccountA), "normal")
}

func entryOf(t *testing.T, h *harness, who viewer) profilestore.Entry {
	t.Helper()
	var e profilestore.Entry
	if err := json.Unmarshal(h.state.Value(profilestore.Key(who.userID, who.profileID)), &e); err != nil {
		t.Fatalf("profile entry: %v", err)
	}
	return e
}

func TestProfileSettingsAndMemoryKeepEachOther(t *testing.T) {
	h := newProfileHarness(t)
	h.script(understandFunny)
	h.askFunny(profileA, "I never want horror. What should I watch?", "")
	before := entryOf(t, h, profileA)
	if len(before.Memory.AvoidGenres) == 0 || len(before.SeenGenres) == 0 || len(before.Conversations) == 0 {
		t.Fatalf("entry after the ask = %+v, want memory, seen genres and a conversation", before)
	}

	wantSettings(t, h.putSettings(profileA, map[string]any{"chattiness": "brief"}), "brief")
	after := entryOf(t, h, profileA)
	if !reflect.DeepEqual(after.Memory, before.Memory) || !reflect.DeepEqual(after.SeenGenres, before.SeenGenres) || !reflect.DeepEqual(after.Conversations, before.Conversations) {
		t.Fatalf("the settings save changed the entry:\nbefore %+v\nafter  %+v", before, after)
	}

	h.askFunny(profileA, "something to watch tonight", "")
	last := entryOf(t, h, profileA)
	if last.Behavior.Chattiness != "brief" || len(last.Conversations) != 2 {
		t.Fatalf("entry after a second ask = %+v, want brief kept and two conversations", last)
	}
	wantSettings(t, h.getSettings(profileA), "brief")
}

func TestProfileSettingsRejectsBadInput(t *testing.T) {
	h := newProfileHarness(t)
	wantSettings(t, h.putSettings(profileA, map[string]any{"chattiness": "brief"}), "brief")
	writes := h.state.Writes()

	for _, body := range []string{`{"chattiness":"loud"}`, `{"chattiness":"Brief"}`, `{"chattiness":""}`, `{"chattiness":3}`} {
		wantError(t, h.putSettings(profileA, body), 400, "bad_chattiness")
	}
	for _, body := range []string{"", "not json", "[]", "null", `{"chattiness":"normal"} {}`, `{"chattiness":"normal","personality":"x"}`} {
		r := h.putSettings(profileA, body)
		if r.status != 400 || r.body["error"] != "bad_body" {
			t.Fatalf("PUT %q = %d %s, want 400 bad_body", body, r.status, r.raw)
		}
	}
	if h.state.Writes() != writes {
		t.Fatalf("bad bodies wrote %d times, want none", h.state.Writes()-writes)
	}
	wantSettings(t, h.getSettings(profileA), "brief")
}

func TestProfileSettingsEmptyPutWritesNothing(t *testing.T) {
	h := newProfileHarness(t)
	wantSettings(t, h.putSettings(profileA, `{}`), "normal")
	if h.state.Writes() != 0 {
		t.Fatalf("PUT {} wrote %d times, want none", h.state.Writes())
	}
	wantSettings(t, h.putSettings(profileA, map[string]any{"chattiness": "brief"}), "brief")
	writes := h.state.Writes()
	wantSettings(t, h.putSettings(profileA, `{}`), "brief")
	wantSettings(t, h.putSettings(profileA, `{"chattiness":null}`), "brief")
	if h.state.Writes() != writes {
		t.Fatalf("PUTs without a value wrote %d times, want none", h.state.Writes()-writes)
	}
}

func TestProfileSettingsNeedProfile(t *testing.T) {
	h := newProfileHarness(t)
	wantError(t, h.getSettings(accountNoProfl), 403, codeNoProfile)
	wantError(t, h.putSettings(accountNoProfl, map[string]any{"chattiness": "brief"}), 403, codeNoProfile)
	wantError(t, h.putSettings(accountNoProfl, "not json"), 403, codeNoProfile)
	if h.state.Writes() != 0 {
		t.Fatalf("requests without a profile wrote %d times, want none", h.state.Writes())
	}
}

func TestProfileSettingsStoreFailure(t *testing.T) {
	h := newProfileHarness(t)
	st := &failingState{FakeState: h.state}
	h.useState(st)
	wantSettings(t, h.putSettings(profileA, map[string]any{"chattiness": "brief"}), "brief")

	// Silo's store cannot be read.
	st.fail.Store(true)
	wantUnavailable(t, h.getSettings(profileA))
	wantUnavailable(t, h.putSettings(profileA, map[string]any{"chattiness": "chatty"}))
	st.fail.Store(false)
	wantSettings(t, h.getSettings(profileA), "brief")

	// Another write wins three times in a row.
	h.state.ForceConflicts(3)
	wantUnavailable(t, h.putSettings(profileA, map[string]any{"chattiness": "chatty"}))
	wantSettings(t, h.getSettings(profileA), "brief")

	// Silo's key limit leaves no room for profile B's entry.
	h.state.SetMaxKeys(1)
	wantUnavailable(t, h.putSettings(profileB, map[string]any{"chattiness": "chatty"}))
	if h.state.Keys() != 1 {
		t.Fatalf("keys = %d, want only profile A's", h.state.Keys())
	}
	wantSettings(t, h.getSettings(profileB), "normal")
	wantSettings(t, h.getSettings(profileA), "brief")
}

func TestAskUsesProfileChattiness(t *testing.T) {
	h := newProfileHarness(t)
	h.script(understandFunny)
	wantSettings(t, h.putSettings(profileA, map[string]any{"chattiness": "brief"}), "brief")

	before := len(h.model.Chats())
	r := h.askFunny(profileA, funnyAsk, "")
	if brief, normal := h.pickRules(before); !brief || normal {
		t.Fatalf("profile A's new ask sent brief rule %v, normal rule %v; want only the brief rule", brief, normal)
	}
	if r.body["reply"] != "Here are some picks." {
		t.Fatalf("profile A's reply = %q, want one sentence", r.body["reply"])
	}

	before = len(h.model.Chats())
	r = h.askFunny(profileA, "under 90 minutes, please", r.body["conversation_id"].(string))
	if brief, normal := h.pickRules(before); !brief || normal {
		t.Fatalf("profile A's follow-up sent brief rule %v, normal rule %v; want only the brief rule", brief, normal)
	}
	if r.body["reply"] != "Here are some picks." {
		t.Fatalf("profile A's follow-up reply = %q, want one sentence", r.body["reply"])
	}

	before = len(h.model.Chats())
	r = h.askFunny(profileB, funnyAsk, "")
	if brief, normal := h.pickRules(before); brief || !normal {
		t.Fatalf("profile B's ask sent brief rule %v, normal rule %v; want only the normal rule", brief, normal)
	}
	if r.body["reply"] != "Here are some picks. They should fit." {
		t.Fatalf("profile B's reply = %q, want two sentences", r.body["reply"])
	}
}

func TestUnknownStoredChattinessReadsNormal(t *testing.T) {
	h := newProfileHarness(t)
	h.script(understandFunny)
	key := profilestore.Key(profileA.userID, profileA.profileID)
	if _, err := h.state.Write(context.Background(), key, []byte(`{"v":1,"behavior":{"chattiness":"loud"}}`), 0); err != nil {
		t.Fatal(err)
	}
	wantSettings(t, h.getSettings(profileA), "normal")

	before := len(h.model.Chats())
	h.askFunny(profileA, funnyAsk, "")
	if brief, normal := h.pickRules(before); brief || !normal {
		t.Fatalf("the ask sent brief rule %v, normal rule %v; want only the normal rule", brief, normal)
	}
}

func TestAskWithoutProfileEntryUsesNormal(t *testing.T) {
	h := newProfileHarness(t)
	h.script(understandFunny)
	st := &failingState{FakeState: h.state}
	h.useState(st)
	wantSettings(t, h.putSettings(profileA, map[string]any{"chattiness": "brief"}), "brief")

	st.fail.Store(true)
	before := len(h.model.Chats())
	r := h.askFunny(profileA, funnyAsk, "")
	if len(cardList(t, r)) == 0 {
		t.Fatalf("answer = %s, want cards", r.raw)
	}
	if brief, normal := h.pickRules(before); brief || !normal {
		t.Fatalf("the ask sent brief rule %v, normal rule %v; want only the normal rule", brief, normal)
	}
}
