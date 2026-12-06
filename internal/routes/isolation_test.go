package routes

import (
	"slices"
	"strings"
	"testing"

	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
)

// The owner's rule: memory and conversations belong to one profile of one
// account. These two tests each fail when the profile entry's key leaves
// out one of the two ids.

// firstProfileSaysNoHorror runs profile A's ask that states "I never want
// horror", answers "Remember that" so Cue saves it, and returns the
// conversation id.
func firstProfileSaysNoHorror(h *harness) string {
	h.t.Helper()
	r := h.askFunny(profileA, "Honestly, I never want horror. Something funny?", "")
	h.chip(profileA, "Remember that", r)
	return r.body["conversation_id"].(string)
}

// checkNoForeignHistory runs who's ask in conv and checks that it got a new
// conversation, that the model saw none of profile A's turns or remembered
// genres, and that the horror title can appear.
func checkNoForeignHistory(t *testing.T, h *harness, who viewer, conv string) {
	t.Helper()
	before := len(h.model.Chats())
	r := h.askFunny(who, "something to watch tonight", conv)
	if got := r.body["conversation_id"]; got == conv || got == "" {
		t.Fatalf("conversation_id = %v, want a new id, not profile A's %s", got, conv)
	}
	u := userContent(t, h.model.Chats()[before])
	if turns, _ := u["earlier_turns"].([]any); len(turns) != 0 {
		t.Fatalf("the model saw earlier turns %v, want none", turns)
	}
	remembered, _ := u["remembered"].(map[string]any)
	if avoid, _ := remembered["avoid_genres"].([]any); len(avoid) != 0 {
		t.Fatalf("the model saw remembered genres to avoid %v, want none", avoid)
	}
	for _, c := range h.model.Chats()[before:] {
		if strings.Contains(c.Body, "Honestly") {
			t.Fatalf("a model request for this ask carries profile A's words: %s", c.Body)
		}
	}
	if got := ids(cardList(t, r)); !slices.Contains(got, "h1") {
		t.Fatalf("cards = %v, want the horror title h1, since this profile avoids nothing", got)
	}
}

func TestSecondProfileGetsEmptyHistory(t *testing.T) {
	h := newHarness(t)
	h.script(understandFunny, "h1")
	conv := firstProfileSaysNoHorror(h)
	checkNoForeignHistory(t, h, profileB, conv)
}

func TestSameProfileIDOtherAccountGetsEmptyHistory(t *testing.T) {
	h := newHarness(t)
	h.script(understandFunny, "h1")
	conv := firstProfileSaysNoHorror(h)
	checkNoForeignHistory(t, h, otherAccountA, conv)

	// Account B's write left account A's entry alone: A still avoids horror.
	r := h.askFunny(profileA, "something to watch tonight", "")
	if got := ids(cardList(t, r)); slices.Contains(got, "h1") {
		t.Fatalf("profile A's cards = %v, want no horror after account B's ask", got)
	}
}

func TestPendingPreferenceStaysWithProfile(t *testing.T) {
	h := newHarness(t)
	h.script(understandFunny, "h1")
	first := h.askNeverHorror(profileA)
	conv := first.body["conversation_id"].(string)

	for _, who := range []viewer{profileB, otherAccountA} {
		before := len(h.model.Chats())
		r := h.chip(who, "Remember that", first)
		if r.body["reply"] != "There's nothing waiting for an answer." {
			t.Fatalf("%+v: chip answer = %s, want nothing waiting", who, r.raw)
		}
		if got := r.body["conversation_id"]; got == conv || got == "" {
			t.Fatalf("%+v: conversation_id = %v, want a new id, not profile A's %s", who, got, conv)
		}
		if len(h.model.Chats()) != before {
			t.Fatalf("%+v: the chip reached the model", who)
		}
		if raw := h.state.Value(profilestore.Key(who.userID, who.profileID)); len(raw) != 0 {
			t.Fatalf("%+v: entry = %s, want none written", who, raw)
		}
	}
	e := h.savedEntry(profileA)
	c := e.Conversation(conv)
	if len(e.Memory.AvoidGenres) != 0 || c == nil || !slices.Equal(c.Pending.AvoidGenres, []string{"Horror"}) {
		t.Fatalf("profile A memory = %+v, conversation = %+v; want Horror still pending and unsaved", e.Memory, c)
	}
}
