package routes

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/couchnighthq/couchnight-cue/internal/ask"
	"github.com/couchnighthq/couchnight-cue/internal/modelclient"
	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
	"github.com/couchnighthq/couchnight-cue/internal/provider/fakeollama"
)

const funnyAsk = "something funny under two hours"

func item(id, title string, runtime int, genres ...string) map[string]any {
	if genres == nil {
		genres = []string{}
	}
	return map[string]any{
		"item_id": id, "media_type": "movie", "title": title, "year": 2010, "runtime_minutes": runtime,
		"rating": "PG-13", "genres": genres, "overview": "About " + title + ".", "poster_url": "/img/" + id + ".jpg",
	}
}

// userContent decodes the JSON the model client sent as the user message.
func userContent(t *testing.T, c fakeollama.Chat) map[string]any {
	t.Helper()
	var body struct {
		Messages []struct{ Role, Content string } `json:"messages"`
	}
	if err := json.Unmarshal([]byte(c.Body), &body); err != nil {
		t.Fatal(err)
	}
	for _, m := range body.Messages {
		if m.Role == "user" {
			var out map[string]any
			if err := json.Unmarshal([]byte(m.Content), &out); err != nil {
				t.Fatal(err)
			}
			return out
		}
	}
	t.Fatal("chat request has no user message")
	return nil
}

// script makes the fake model answer understand with understand(ask, user
// content), and pick by picking every candidate plus extra ids, with a reply
// and two follow-up chips.
func (h *harness) script(understand func(ask string, u map[string]any) map[string]any, extra ...string) {
	h.model.SetScript(func(c fakeollama.Chat) map[string]any {
		u := userContent(h.t, c)
		askText, _ := u["ask"].(string)
		if c.Tool == modelclient.ToolUnderstand {
			return understand(askText, u)
		}
		var picks []any
		for _, id := range extra {
			picks = append(picks, map[string]any{"item_id": id, "reason": "Extra pick."})
		}
		cands, _ := u["candidates"].([]any)
		for _, x := range cands {
			id := x.(map[string]any)["item_id"]
			picks = append(picks, map[string]any{"item_id": id, "reason": "It fits what you asked for."})
		}
		return map[string]any{"picks": picks, "reply": "Here are some picks. They should fit. Enjoy the night.", "suggestions": []any{"Shorter", "Something newer"}}
	})
}

// poll waits until the ask is no longer thinking.
func (h *harness) poll(id string, who viewer) response {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		r := h.do("GET", "/v1/asks/"+id, who, nil)
		if r.status != 200 {
			h.t.Fatalf("poll = %d %s", r.status, r.raw)
		}
		if r.body["status"] != "thinking" {
			return r
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("ask %s still thinking after 5 seconds", id)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// supply answers one step with items; nil means ok with no items.
type supply func(step map[string]any) []map[string]any

// run drives an ask to its end, answering every round with sup, and
// returns the final poll and every round's steps.
func (h *harness) run(id string, who viewer, sup supply) (response, [][]map[string]any) {
	h.t.Helper()
	var rounds [][]map[string]any
	for range ask.MaxRounds + 1 {
		r := h.poll(id, who)
		if r.body["status"] != "needs_steps" {
			return r, rounds
		}
		st := steps(h.t, r)
		rounds = append(rounds, st)
		var rs []map[string]any
		for _, s := range st {
			rs = append(rs, found(s["step_id"].(string), sup(s)...))
		}
		if post := h.do("POST", "/v1/asks/"+id+"/results", who, results(int(r.body["round"].(float64)), rs...)); post.status != 202 {
			h.t.Fatalf("POST results = %d %s", post.status, post.raw)
		}
	}
	h.t.Fatalf("ask %s asked for more than %d rounds", id, ask.MaxRounds)
	return response{}, nil
}

func query(s map[string]any) string {
	q, _ := s["params"].(map[string]any)["query"].(string)
	return q
}

// funnyLibrary answers the steps of the funny ask: round 1 word search
// items w1 and w2, then candidates.
func funnyLibrary(s map[string]any) []map[string]any {
	switch {
	case s["kind"] == "search_catalog" && query(s) == funnyAsk:
		return []map[string]any{item("w1", "Something Wild", 110, "Comedy"), item("w2", "Funny Farm", 100, "Comedy"), item("wh", "Funny Games", 108, "Horror")}
	case s["kind"] == "search_catalog" && query(s) == "funny":
		return []map[string]any{item("c1", "Game Night", 100, "Comedy"), item("long1", "Long Comedy", 150, "Comedy"), item("c2", "Short Laughs", 85, "Comedy")}
	case s["kind"] == "for_you":
		return []map[string]any{item("c3", "Heist Fun", 95, "Comedy", "Crime"), item("nort", "No Runtime", 0, "Comedy")}
	case s["kind"] == "watch_tonight":
		return []map[string]any{item("c4", "Late Show", 118, "Comedy"), item("h1", "Scream Night", 90, "Horror")}
	}
	return nil
}

func understandFunny(askText string, _ map[string]any) map[string]any {
	f := map[string]any{"query": "funny", "runtime_max": 120, "genres": []any{"Comedy"}}
	if strings.Contains(askText, "90 minutes") {
		f["runtime_max"] = 90
	}
	if strings.Contains(strings.ToLower(askText), "never want horror") {
		f["remember_avoid_genres"] = []any{"Horror"}
	}
	return f
}

func cardList(t *testing.T, r response) []map[string]any {
	t.Helper()
	raw, _ := r.body["cards"].([]any)
	var out []map[string]any
	for _, c := range raw {
		out = append(out, c.(map[string]any))
	}
	return out
}

func ids(cards []map[string]any) []string {
	var out []string
	for _, c := range cards {
		out = append(out, c["item_id"].(string))
	}
	return out
}

func TestOpenAskReturnsCheckedCards(t *testing.T) {
	h := newHarness(t)
	h.script(understandFunny, "ghost", "long1")
	id := h.startAsk(profileA, map[string]any{"text": funnyAsk})
	r, rounds := h.run(id, profileA, funnyLibrary)

	if len(rounds) != 2 {
		t.Fatalf("rounds = %v, want the word search and one candidate round", rounds)
	}
	var kinds []string
	for _, s := range rounds[1] {
		kinds = append(kinds, s["kind"].(string))
	}
	for _, k := range []string{"search_catalog", "for_you", "watch_tonight"} {
		if !slices.Contains(kinds, k) {
			t.Fatalf("round 2 kinds = %v, want %s", kinds, k)
		}
	}
	if r.body["status"] != "done" {
		t.Fatalf("answer = %s, want done", r.raw)
	}
	cards := cardList(t, r)
	if len(cards) < 3 || len(cards) > 6 {
		t.Fatalf("got %d cards, want 3 to 6: %s", len(cards), r.raw)
	}
	posted := []string{"c1", "c2", "c3", "c4", "h1"}
	for _, c := range cards {
		if !slices.Contains(posted, c["item_id"].(string)) {
			t.Errorf("card %v is not from the posted candidates, or breaks the runtime limit", c["item_id"])
		}
		if c["runtime_minutes"].(float64) > 120 || c["reason"] == "" || c["kind"] != "play" {
			t.Errorf("card %v breaks the runtime filter or has no reason", c)
		}
	}
	if s, _ := r.body["suggestions"].([]any); len(s) == 0 {
		t.Fatalf("suggestions = %v, want chips", r.body["suggestions"])
	}
}

func TestModelWorkRunsInBackground(t *testing.T) {
	h := newHarness(t)
	h.script(understandFunny)
	h.model.SetChatDelay(400 * time.Millisecond)
	id := h.startAsk(profileA, map[string]any{"text": funnyAsk})
	st := steps(t, h.do("GET", "/v1/asks/"+id, profileA, nil))

	start := time.Now()
	post := h.do("POST", "/v1/asks/"+id+"/results", profileA, results(1, found(st[0]["step_id"].(string), funnyLibrary(st[0])...)))
	if post.status != 202 || time.Since(start) > 200*time.Millisecond {
		t.Fatalf("POST results = %d after %v, want 202 before the model answers", post.status, time.Since(start))
	}
	if r := h.do("GET", "/v1/asks/"+id, profileA, nil); r.body["status"] != "thinking" {
		t.Fatalf("poll while the model works = %s, want thinking", r.raw)
	}
	if r := h.poll(id, profileA); r.body["status"] != "needs_steps" {
		t.Fatalf("poll after the model answered = %s, want needs_steps", r.raw)
	}
}

func TestExactAskSkipsModel(t *testing.T) {
	h := newHarness(t)
	h.script(understandFunny)
	id := h.startAsk(profileA, map[string]any{"text": "The Incredibles"})
	r, _ := h.run(id, profileA, func(map[string]any) []map[string]any { return []map[string]any{incredibles("9")} })
	if r.body["status"] != "done" || len(cardList(t, r)) != 1 {
		t.Fatalf("answer = %s, want one Play card", r.raw)
	}
	if n := len(h.model.Chats()); n != 0 {
		t.Fatalf("the model got %d requests, want none", n)
	}
	if n := h.state.Writes(); n != 0 {
		t.Fatalf("the exact ask wrote instance state %d times, want none", n)
	}
}

func TestNamedTitleAsksSimilar(t *testing.T) {
	h := newHarness(t)
	h.script(func(string, map[string]any) map[string]any {
		return map[string]any{"reference_title": "Arcane"}
	}, "arc")
	arcane := item("arc", "Arcane", 40, "Animation")
	id := h.startAsk(profileA, map[string]any{"text": "something like Arcane"})
	r, rounds := h.run(id, profileA, func(s map[string]any) []map[string]any {
		switch {
		case s["kind"] == "search_catalog" && query(s) == "Arcane":
			return []map[string]any{arcane}
		case s["kind"] == "similar":
			return []map[string]any{item("s1", "Castlevania", 25, "Animation"), arcane}
		}
		return nil
	})
	if len(rounds) != 3 {
		t.Fatalf("rounds = %v, want 3", rounds)
	}
	sim := rounds[2][0]
	if sim["kind"] != "similar" || sim["params"].(map[string]any)["item_id"] != "arc" {
		t.Fatalf("round 3 = %v, want similar for arc", rounds[2])
	}
	if got := ids(cardList(t, r)); !slices.Equal(got, []string{"s1"}) {
		t.Fatalf("cards = %v, want s1 only: the named title itself is never a card", got)
	}
}

// askFunny runs the funny ask to its end and returns the answer.
func (h *harness) askFunny(who viewer, text, conversationID string) response {
	h.t.Helper()
	body := map[string]any{"text": text}
	if conversationID != "" {
		body["conversation_id"] = conversationID
	}
	r, _ := h.run(h.startAsk(who, body), who, funnyLibrary)
	if r.body["status"] != "done" {
		h.t.Fatalf("answer = %s, want done", r.raw)
	}
	return r
}

func TestFollowUpNarrowsAndSuggests(t *testing.T) {
	h := newHarness(t)
	h.script(understandFunny)
	first := h.askFunny(profileA, funnyAsk, "")
	conv := first.body["conversation_id"].(string)

	before := len(h.model.Chats())
	id := h.startAsk(profileA, map[string]any{"text": "under 90 minutes, please", "conversation_id": conv})
	r, rounds := h.run(id, profileA, funnyLibrary)
	for _, s := range rounds[0] {
		if query(s) == "under 90 minutes, please" {
			t.Fatalf("follow-up round 1 = %v, want no word search", rounds[0])
		}
	}
	if r.body["conversation_id"] != conv {
		t.Fatalf("conversation_id = %v, want %s", r.body["conversation_id"], conv)
	}
	u := userContent(t, h.model.Chats()[before])
	turns, _ := u["earlier_turns"].([]any)
	if len(turns) != 1 || turns[0].(map[string]any)["ask"] != funnyAsk {
		t.Fatalf("model got earlier turns %v, want the first ask", u["earlier_turns"])
	}
	cards := cardList(t, r)
	if len(cards) == 0 {
		t.Fatalf("no cards: %s", r.raw)
	}
	for _, c := range cards {
		if c["runtime_minutes"].(float64) > 90 {
			t.Errorf("card %v is over 90 minutes", c["item_id"])
		}
	}
	if s, _ := r.body["suggestions"].([]any); len(s) == 0 {
		t.Fatalf("suggestions = %v, want chips", r.body["suggestions"])
	}
}

func TestStatedPreferenceAppliesToLaterAsk(t *testing.T) {
	h := newHarness(t)
	h.script(understandFunny, "h1")
	first := h.askFunny(profileA, "I never want horror. What should I watch?", "")
	h.chip(profileA, "Remember that", first)
	r := h.askFunny(profileA, "something to watch tonight", "")
	if got := ids(cardList(t, r)); slices.Contains(got, "h1") || len(got) == 0 {
		t.Fatalf("cards = %v, want some and no horror", got)
	}
}

func TestLocalGenreNameIsMatched(t *testing.T) {
	h := newHarness(t)
	var offered bool
	h.script(func(askText string, u map[string]any) map[string]any {
		names, _ := u["genre_names"].([]any)
		if strings.Contains(askText, "jamais") {
			offered = slices.Contains(names, any("Horreur"))
			return map[string]any{"remember_avoid_genres": []any{"Horror", "Horreur"}}
		}
		return map[string]any{"query": "film"}
	}, "fr1")
	french := func(s map[string]any) []map[string]any {
		if s["kind"] == "search_catalog" && query(s) == "film" {
			return []map[string]any{item("fr1", "La Nuit", 90, "Horreur"), item("fr2", "Le Rire", 90, "Comédie")}
		}
		if s["kind"] == "search_catalog" {
			return []map[string]any{item("x1", "Les Yeux", 90, "Horreur")}
		}
		return nil
	}
	r, _ := h.run(h.startAsk(profileA, map[string]any{"text": "je ne veux jamais d'horreur"}), profileA, french)
	if r.body["status"] != "done" || !offered {
		t.Fatalf("answer = %s, offered Horreur = %v; want done with Horreur in the genre list", r.raw, offered)
	}
	h.chip(profileA, "Remember that", r)
	r, _ = h.run(h.startAsk(profileA, map[string]any{"text": "un film ce soir"}), profileA, french)
	if got := ids(cardList(t, r)); slices.Contains(got, "fr1") || !slices.Contains(got, "fr2") {
		t.Fatalf("cards = %v, want fr2 and no Horreur title", got)
	}
	var e profilestore.Entry
	_ = json.Unmarshal(h.state.Value(profilestore.Key(profileA.userID, profileA.profileID)), &e)
	if !slices.Contains(e.SeenGenres, "Horreur") {
		t.Fatalf("seen genres = %v, want Horreur", e.SeenGenres)
	}
}

func TestModelDownReturnsWordSearchCards(t *testing.T) {
	h := newHarness(t)
	h.script(understandFunny)
	h.chip(profileA, "Remember that", h.askFunny(profileA, "I never want horror", ""))
	h.model.SetDown(true)

	r := h.askFunny(profileA, funnyAsk, "")
	cards := cardList(t, r)
	if got := ids(cards); !slices.Equal(got, []string{"w1", "w2"}) {
		t.Fatalf("cards = %v, want the word search results w1 and w2 without the horror title", got)
	}
	for _, c := range cards {
		if c["reason"] != ask.ReasonWords {
			t.Errorf("reason = %q, want %q", c["reason"], ask.ReasonWords)
		}
	}
	if s, _ := r.body["suggestions"].([]any); len(s) != 0 {
		t.Fatalf("suggestions = %v, want none", s)
	}
}

func TestAskAnswersWhenSaveFails(t *testing.T) {
	h := newHarness(t)
	h.script(understandFunny)
	h.state.ForceConflicts(3)
	r := h.askFunny(profileA, funnyAsk, "")
	if len(cardList(t, r)) == 0 || h.state.Keys() != 0 {
		t.Fatalf("after three conflicts: %s with %d keys saved, want cards and nothing saved", r.raw, h.state.Keys())
	}

	h.askFunny(profileB, funnyAsk, "")
	h.state.SetMaxKeys(1)
	r = h.askFunny(profileA, funnyAsk, "")
	if len(cardList(t, r)) == 0 || h.state.Keys() != 1 {
		t.Fatalf("at the key limit: %s with %d keys, want cards and only profile B's key", r.raw, h.state.Keys())
	}
}

// understandNoHorror reads an ask with "no horror" as a one-off avoid, and
// any other ask as understandFunny does.
func understandNoHorror(askText string, u map[string]any) map[string]any {
	f := understandFunny(askText, u)
	if strings.Contains(strings.ToLower(askText), "no horror") {
		f["avoid_genres"] = []any{"Horror"}
	}
	return f
}

// savedEntry returns who's saved profile entry.
func (h *harness) savedEntry(who viewer) profilestore.Entry {
	h.t.Helper()
	var e profilestore.Entry
	if raw := h.state.Value(profilestore.Key(who.userID, who.profileID)); len(raw) > 0 {
		if err := json.Unmarshal(raw, &e); err != nil {
			h.t.Fatal(err)
		}
	}
	return e
}

func TestChatAvoidLastsForConversation(t *testing.T) {
	h := newHarness(t)
	h.script(understandNoHorror, "h1")
	first := h.askFunny(profileA, "something funny, no horror", "")
	if got := ids(cardList(t, first)); slices.Contains(got, "h1") || len(got) == 0 {
		t.Fatalf("cards = %v, want some and no horror", got)
	}
	conv := first.body["conversation_id"].(string)

	// The follow-up's reading leaves Horror out of avoid_genres; the chat
	// still avoids it.
	r := h.askFunny(profileA, "Shorter", conv)
	if got := ids(cardList(t, r)); slices.Contains(got, "h1") || len(got) == 0 {
		t.Fatalf("follow-up cards = %v, want some and no horror", got)
	}
	if m := h.savedEntry(profileA).Memory; len(m.AvoidGenres) != 0 {
		t.Fatalf("memory = %+v, want nothing saved for a one-off avoid", m)
	}
	r = h.askFunny(profileA, "something to watch tonight", "")
	if got := ids(cardList(t, r)); !slices.Contains(got, "h1") {
		t.Fatalf("new conversation cards = %v, want the horror title h1", got)
	}
}

func TestDegreeRemovesNoTitle(t *testing.T) {
	h := newHarness(t)
	h.script(func(string, map[string]any) map[string]any {
		return map[string]any{"query": "funny", "mood": "not too scary"}
	}, "h1")
	r := h.askFunny(profileA, "something not too scary", "")
	if got := ids(cardList(t, r)); !slices.Contains(got, "h1") {
		t.Fatalf("cards = %v, want the horror title h1: a degree removes no title", got)
	}
}

// chip sends a suggestion chip's text as an ask in after's conversation and
// returns Cue's answer. A chip's answer is done at once, with no steps.
func (h *harness) chip(who viewer, text string, after response) response {
	h.t.Helper()
	conv, _ := after.body["conversation_id"].(string)
	r := h.poll(h.startAsk(who, map[string]any{"text": text, "conversation_id": conv}), who)
	if r.body["status"] != "done" {
		h.t.Fatalf("chip %q = %s, want done", text, r.raw)
	}
	return r
}

func suggestions(r response) []string {
	var out []string
	raw, _ := r.body["suggestions"].([]any)
	for _, s := range raw {
		out = append(out, s.(string))
	}
	return out
}

const (
	neverHorror = "I never want horror. What should I watch?"
	offerHorror = "Want me to remember that you never want Horror?"
)

// askNeverHorror runs who's "I never want horror" ask, checks that Cue
// leaves out horror, saves nothing and asks whether to remember, and
// returns the answer.
func (h *harness) askNeverHorror(who viewer) response {
	h.t.Helper()
	r := h.askFunny(who, neverHorror, "")
	if got := ids(cardList(h.t, r)); slices.Contains(got, "h1") || len(got) == 0 {
		h.t.Fatalf("cards = %v, want some and no horror", got)
	}
	if reply, _ := r.body["reply"].(string); !strings.HasSuffix(reply, " "+offerHorror) {
		h.t.Fatalf("reply = %q, want it to end with %q", reply, offerHorror)
	}
	if got := suggestions(r); !slices.Equal(got, []string{"Remember that", "Just this time"}) {
		h.t.Fatalf("suggestions = %v, want Remember that and Just this time", got)
	}
	if m := h.savedEntry(who).Memory; len(m.AvoidGenres) != 0 {
		h.t.Fatalf("memory = %+v, want nothing saved before Remember that", m)
	}
	return r
}

func TestLastingPreferenceWaitsForRememberChip(t *testing.T) {
	h := newHarness(t)
	h.script(understandFunny, "h1")
	first := h.askNeverHorror(profileA)

	before := len(h.model.Chats())
	r := h.chip(profileA, "Remember that", first)
	if r.body["reply"] != "Got it. I'll remember that you never want Horror." || r.body["conversation_id"] != first.body["conversation_id"] {
		t.Fatalf("chip answer = %s, want the remember reply in the same chat", r.raw)
	}
	if len(h.model.Chats()) != before || len(cardList(t, r)) != 0 {
		t.Fatalf("chip answer = %s after %d model calls, want no cards and no model call", r.raw, len(h.model.Chats())-before)
	}
	if m := h.savedEntry(profileA).Memory; !slices.Equal(m.AvoidGenres, []string{"Horror"}) {
		t.Fatalf("memory = %+v, want Horror saved", m)
	}
	r = h.askFunny(profileA, "something to watch tonight", "")
	if got := ids(cardList(t, r)); slices.Contains(got, "h1") || len(got) == 0 {
		t.Fatalf("new conversation cards = %v, want some and no horror", got)
	}
}

func TestJustThisTimeSavesNothing(t *testing.T) {
	h := newHarness(t)
	h.script(understandFunny, "h1")
	first := h.askNeverHorror(profileA)

	r := h.chip(profileA, "Just this time", first)
	if r.body["reply"] != "Okay, only for this chat." || len(suggestions(r)) != 0 {
		t.Fatalf("chip answer = %s, want the only-this-chat reply and no chips", r.raw)
	}
	if m := h.savedEntry(profileA).Memory; len(m.AvoidGenres) != 0 {
		t.Fatalf("memory = %+v, want nothing saved", m)
	}
	r = h.askFunny(profileA, "Shorter", first.body["conversation_id"].(string))
	if got := ids(cardList(t, r)); slices.Contains(got, "h1") || len(got) == 0 {
		t.Fatalf("same chat cards = %v, want some and no horror", got)
	}
	r = h.askFunny(profileA, "something to watch tonight", "")
	if got := ids(cardList(t, r)); !slices.Contains(got, "h1") {
		t.Fatalf("new conversation cards = %v, want the horror title h1", got)
	}
}

func TestDeclinedPreferenceNotOfferedAgain(t *testing.T) {
	h := newHarness(t)
	// The model reads the earlier "I never want horror" again on every
	// follow-up and repeats it as a lasting preference.
	h.script(func(askText string, u map[string]any) map[string]any {
		f := understandFunny(askText, u)
		f["remember_avoid_genres"] = []any{"Horror"}
		return f
	}, "h1")
	first := h.askNeverHorror(profileA)
	h.chip(profileA, "Just this time", first)

	r := h.askFunny(profileA, "Shorter", first.body["conversation_id"].(string))
	if reply, _ := r.body["reply"].(string); strings.Contains(reply, "remember") {
		t.Fatalf("reply = %q, want no second offer", reply)
	}
	if got := suggestions(r); slices.Contains(got, "Remember that") || slices.Contains(got, "Just this time") {
		t.Fatalf("suggestions = %v, want no offer chips", got)
	}
	if got := ids(cardList(t, r)); slices.Contains(got, "h1") {
		t.Fatalf("cards = %v, want no horror in this chat", got)
	}
}

func TestWantWithdrawsPendingAvoid(t *testing.T) {
	h := newHarness(t)
	h.script(func(askText string, u map[string]any) map[string]any {
		f := understandFunny(askText, u)
		if strings.Contains(askText, "a little scary") {
			f["genres"] = []any{"Horror"}
		}
		return f
	}, "h1")
	first := h.askNeverHorror(profileA)

	r := h.askFunny(profileA, "actually, something a little scary", first.body["conversation_id"].(string))
	if got := ids(cardList(t, r)); !slices.Contains(got, "h1") {
		t.Fatalf("cards = %v, want the horror title the ask wants", got)
	}
	r = h.chip(profileA, "Remember that", first)
	if r.body["reply"] != "There's nothing waiting for an answer." {
		t.Fatalf("chip answer = %s, want nothing waiting: the want withdrew the pending avoid", r.raw)
	}
	if m := h.savedEntry(profileA).Memory; len(m.AvoidGenres) != 0 {
		t.Fatalf("memory = %+v, want no Horror saved", m)
	}
}

// understandScary reads "a little scary" as wanting Horror, and any other
// ask as understandFunny does.
func understandScary(askText string, u map[string]any) map[string]any {
	f := understandFunny(askText, u)
	if strings.Contains(askText, "a little scary") {
		f["genres"] = []any{"Horror"}
	}
	return f
}

const offerForget = "You asked me to always leave out Horror. Want me to forget that?"

// askScaryWithHorrorRemembered saves "never horror" for profile A, then asks
// for something a little scary in a new chat and checks that the ask wins
// for this ask only.
func (h *harness) askScaryWithHorrorRemembered() response {
	h.t.Helper()
	h.chip(profileA, "Remember that", h.askNeverHorror(profileA))
	r := h.askFunny(profileA, "something a little scary", "")
	if got := ids(cardList(h.t, r)); !slices.Contains(got, "h1") {
		h.t.Fatalf("cards = %v, want the horror title the ask wants", got)
	}
	if reply, _ := r.body["reply"].(string); !strings.HasSuffix(reply, " "+offerForget) {
		h.t.Fatalf("reply = %q, want it to end with %q", reply, offerForget)
	}
	if got := suggestions(r); !slices.Equal(got, []string{"Forget it"}) {
		h.t.Fatalf("suggestions = %v, want only Forget it", got)
	}
	if m := h.savedEntry(profileA).Memory; !slices.Equal(m.AvoidGenres, []string{"Horror"}) {
		h.t.Fatalf("memory = %+v, want Horror still remembered", m)
	}
	return r
}

func TestAskedGenreBeatsRememberedAvoid(t *testing.T) {
	h := newHarness(t)
	h.script(understandScary, "h1")
	scary := h.askScaryWithHorrorRemembered()

	// A follow-up that still wants Horror gets horror cards but no second
	// forget question: Cue asks about a genre once per chat.
	r := h.askFunny(profileA, "shorter, still a little scary", scary.body["conversation_id"].(string))
	if got := ids(cardList(t, r)); !slices.Contains(got, "h1") {
		t.Fatalf("follow-up cards = %v, want the horror title the ask wants", got)
	}
	if reply, _ := r.body["reply"].(string); strings.Contains(reply, "forget") {
		t.Fatalf("follow-up reply = %q, want no second forget question", reply)
	}
	if got := suggestions(r); slices.Contains(got, "Forget it") {
		t.Fatalf("follow-up suggestions = %v, want the model's chips, not Forget it", got)
	}

	r = h.askFunny(profileA, "something to watch tonight", "")
	if got := ids(cardList(t, r)); slices.Contains(got, "h1") {
		t.Fatalf("next new chat cards = %v, want no horror: the override was for one ask", got)
	}
}

func TestForgetChipKeepsChatAvoid(t *testing.T) {
	h := newHarness(t)
	h.script(func(askText string, u map[string]any) map[string]any {
		f := understandScary(askText, u)
		if strings.Contains(askText, "no horror") {
			f["avoid_genres"] = []any{"Horror"}
		}
		return f
	}, "h1")
	scary := h.askScaryWithHorrorRemembered()
	conv := scary.body["conversation_id"].(string)

	// Later in the same chat the person says "no horror", then taps the
	// older "Forget it". The memory forgets Horror; the chat keeps leaving
	// it out.
	h.askFunny(profileA, "no horror after all", conv)
	h.chip(profileA, "Forget it", scary)
	if m := h.savedEntry(profileA).Memory; len(m.AvoidGenres) != 0 {
		t.Fatalf("memory = %+v, want Horror forgotten", m)
	}
	r := h.askFunny(profileA, "Shorter", conv)
	if got := ids(cardList(t, r)); slices.Contains(got, "h1") || len(got) == 0 {
		t.Fatalf("same chat cards = %v, want some and no horror: the chat said no horror", got)
	}
}

func TestForgetChipRemovesAvoid(t *testing.T) {
	h := newHarness(t)
	h.script(understandScary, "h1")
	scary := h.askScaryWithHorrorRemembered()
	r := h.chip(profileA, "Forget it", scary)
	if r.body["reply"] != "Done. I'll stop leaving out Horror." || r.body["conversation_id"] != scary.body["conversation_id"] {
		t.Fatalf("chip answer = %s, want the forget reply in the same chat", r.raw)
	}
	if m := h.savedEntry(profileA).Memory; len(m.AvoidGenres) != 0 {
		t.Fatalf("memory = %+v, want Horror forgotten", m)
	}
	r = h.askFunny(profileA, "something to watch tonight", "")
	if got := ids(cardList(t, r)); !slices.Contains(got, "h1") {
		t.Fatalf("new conversation cards = %v, want the horror title h1", got)
	}
}
