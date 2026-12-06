package ask

import (
	"context"
	"strings"
	"testing"

	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
)

// answer posts one result per step of the open round, made by fn, and
// returns the ask once background work has finished.
func (h *openHarness) answer(id string, fn func(Step) Result) View {
	h.t.Helper()
	v := h.view(id)
	if v.Status != StatusNeedsSteps {
		h.t.Fatalf("status = %s (%s), want needs_steps", v.Status, v.Reply)
	}
	var rs []Result
	for _, st := range v.Steps {
		r := fn(st)
		r.StepID = st.StepID
		rs = append(rs, r)
	}
	if err := h.asker.SubmitResults(h.o, id, v.Round, rs); err != nil {
		h.t.Fatal(err)
	}
	return h.view(id)
}

// requestWorld answers a round's steps: search_catalog from bySearch, the
// other library kinds from byKind, request_status with may, and
// search_request_media with requests.
type requestWorld struct {
	bySearch map[string][]Item
	byKind   map[string][]Item
	status   Result // the request_status result; StepID is filled in
	requests []Item
}

func (w requestWorld) result(st Step) Result {
	switch st.Kind {
	case KindRequestStatus:
		return w.status
	case KindSearchRequestMedia:
		return Result{OK: true, Items: w.requests}
	case KindSearchCatalog:
		return Result{OK: true, Items: w.bySearch[stepQuery(st)]}
	}
	return Result{OK: true, Items: w.byKind[st.Kind]}
}

func mayRequest(b bool) Result { return Result{OK: true, MayRequest: &b} }

func toRequest(tmdb int, title string) Item {
	return Item{TMDBID: tmdb, MediaType: "movie", Title: title, Year: 2027}
}

func kinds(steps []Step) []string {
	var out []string
	for _, s := range steps {
		out = append(out, s.Kind)
	}
	return out
}

func stepOf(steps []Step, kind string) (Step, bool) {
	for _, s := range steps {
		if s.Kind == kind {
			return s, true
		}
	}
	return Step{}, false
}

// pickAll is a model that reads every ask as "funny" and picks every
// candidate.
func pickAll() *fakeModel {
	return &fakeModel{understand: understandAs(Filters{Query: "funny"}), pick: func(_ context.Context, c []Candidate) (PickResult, error) {
		var p []Pick
		for _, x := range c {
			p = append(p, Pick{ItemID: x.ItemID, Reason: "Fits."})
		}
		return PickResult{Picks: p, Reply: "Here are some picks."}, nil
	}}
}

// missRound1 starts text and answers round 1 with a title that does not
// match it, so the ask goes on to round 2.
func (h *openHarness) missRound1(text string) string {
	h.t.Helper()
	id := h.start(text)
	h.answer(id, func(Step) Result { return Result{OK: true, Items: []Item{movie("w1", 90)}} })
	return id
}

const missingTitle = "Dune Part Three"

func TestMissAddsRequestStepsToRound2(t *testing.T) {
	h := newOpen(t, pickAll())
	id := h.missRound1("play " + missingTitle)
	v := h.view(id)
	if v.Round != 2 {
		t.Fatalf("view = %+v, want round 2", v)
	}
	for _, k := range []string{KindSearchCatalog, KindForYou, KindWatchTonight, KindRequestStatus, KindSearchRequestMedia} {
		if _, ok := stepOf(v.Steps, k); !ok {
			t.Fatalf("round 2 kinds = %v, want %s", kinds(v.Steps), k)
		}
	}
	search, _ := stepOf(v.Steps, KindSearchRequestMedia)
	if q := stepQuery(search); q != missingTitle {
		t.Fatalf("search_request_media query = %q, want the cleaned ask %q", q, missingTitle)
	}
}

func TestModelDownAsksRequestStepsOnly(t *testing.T) {
	h := newOpen(t, nil)
	id := h.missRound1(missingTitle)
	v := h.view(id)
	if v.Status != StatusNeedsSteps || v.Round != 2 || len(v.Steps) != 2 {
		t.Fatalf("view = %+v, want round 2 with two steps", v)
	}
	if got := strings.Join(kinds(v.Steps), ","); got != KindRequestStatus+","+KindSearchRequestMedia {
		t.Fatalf("round 2 kinds = %s, want only the request steps", got)
	}
	w := requestWorld{status: mayRequest(true), requests: []Item{toRequest(1, missingTitle)}}
	v = h.answer(id, w.result)
	if v.Status != StatusDone || len(v.Cards) != 2 || v.Cards[0].Kind != CardRequest || v.Cards[1].ItemID != "w1" {
		t.Fatalf("answer = %+v, want the Request card then the word-search card", v)
	}
}

func TestFollowUpHasNoRequestSteps(t *testing.T) {
	h := newOpen(t, pickAll())
	id := h.missRound1("something funny")
	v := h.answer(id, requestWorld{byKind: map[string][]Item{KindForYou: {movie("f1", 90)}}}.result)
	if v.Status != StatusDone {
		t.Fatalf("first ask = %+v, want done", v)
	}
	job, err := h.asker.Start(context.Background(), h.o, missingTitle, v.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	f := h.view(job.ID)
	if f.Status != StatusNeedsSteps {
		t.Fatalf("follow-up = %+v, want needs_steps", f)
	}
	for _, k := range []string{KindRequestStatus, KindSearchRequestMedia} {
		if _, ok := stepOf(f.Steps, k); ok {
			t.Fatalf("follow-up kinds = %v, want no %s", kinds(f.Steps), k)
		}
	}
}

// exactWorld has one library title that passes the filters and, in the
// request search, the asked title and one other.
func exactWorld(may bool) requestWorld {
	return requestWorld{
		bySearch: map[string][]Item{"funny": {movie("c1", 90)}},
		status:   mayRequest(may),
		requests: []Item{toRequest(11, "Dune: Part Three"), toRequest(12, "Dune")},
	}
}

func TestExactMissingTitleGetsRequestCard(t *testing.T) {
	h := newOpen(t, pickAll())
	id := h.missRound1(missingTitle)
	v := h.answer(id, exactWorld(true).result)
	if v.Status != StatusDone || len(v.Cards) != 2 {
		t.Fatalf("answer = %+v, want a Request card and a library card", v)
	}
	c := v.Cards[0]
	if c.Kind != CardRequest || c.TMDBID != 11 || c.MediaType != "movie" || c.Reason != ReasonRequest || c.ItemID != "" {
		t.Fatalf("first card = %+v, want the Request card for tmdb 11", c)
	}
	if v.Cards[1].Kind != CardPlay || v.Cards[1].ItemID != "c1" {
		t.Fatalf("second card = %+v, want the library card c1", v.Cards[1])
	}
	if !strings.HasPrefix(v.Reply, `"Dune: Part Three" isn't in your library yet`) {
		t.Fatalf("reply = %q, want it to start with the request sentence", v.Reply)
	}
}

func TestNoRequestCardWhenProfileMayNotRequest(t *testing.T) {
	h := newOpen(t, pickAll())
	id := h.missRound1(missingTitle)
	v := h.answer(id, exactWorld(false).result)
	if v.Status != StatusDone || len(v.Cards) != 1 || v.Cards[0].Kind != CardPlay {
		t.Fatalf("answer = %+v, want only the library card", v)
	}
	if strings.Contains(v.Reply, "request") {
		t.Fatalf("reply = %q, want no word of requests", v.Reply)
	}
}

func TestNoRequestCardWhenStatusStepFails(t *testing.T) {
	search := Result{OK: true, Items: []Item{toRequest(11, missingTitle)}}
	for name, status := range map[string]Result{
		"silo error":  {OK: false, Error: "silo_error"},
		"unsupported": {OK: false, Error: "unsupported_step"},
		"no answer":   {OK: true},
	} {
		if cards, prefix := RequestCards(missingTitle, status, search, 0, nil); len(cards) != 0 || prefix != "" {
			t.Errorf("%s: cards = %+v, prefix %q, want none", name, cards, prefix)
		}
	}
}

func TestNoLibraryCardsGivesThreeRequestCards(t *testing.T) {
	h := newOpen(t, pickAll())
	id := h.missRound1("something funny")
	w := requestWorld{status: mayRequest(true), requests: []Item{
		toRequest(1, "One"), toRequest(2, "Two"), toRequest(3, "Three"), toRequest(4, "Four"), toRequest(5, "Five"),
	}}
	v := h.answer(id, w.result)
	if v.Status != StatusDone || len(v.Cards) != MaxRequestCards {
		t.Fatalf("answer = %+v, want 3 Request cards", v)
	}
	for i, c := range v.Cards {
		if c.Kind != CardRequest || c.TMDBID != i+1 {
			t.Errorf("card %d = %+v, want the Request card for tmdb %d", i, c, i+1)
		}
	}
	if v.Reply != replyRequestLoose {
		t.Fatalf("reply = %q, want %q", v.Reply, replyRequestLoose)
	}
}

func TestLibraryCardsSuppressLooseRequestCards(t *testing.T) {
	h := newOpen(t, pickAll())
	id := h.missRound1("something funny")
	w := requestWorld{bySearch: map[string][]Item{"funny": {movie("c1", 90)}}, status: mayRequest(true), requests: []Item{toRequest(1, "One"), toRequest(2, "Two")}}
	v := h.answer(id, w.result)
	if v.Status != StatusDone || cardIDs(v.Cards) != "c1" {
		t.Fatalf("answer = %+v, want only the library card", v)
	}
}

func TestRequestCardItemRules(t *testing.T) {
	inLibrary := toRequest(1, "In Library")
	inLibrary.ItemID = "lib1"
	noTMDB := toRequest(0, "No TMDB")
	long := toRequest(3, "Very Long")
	long.RuntimeMinutes = 400
	search := Result{OK: true, Items: []Item{inLibrary, noTMDB, long}}
	cards, _ := RequestCards("something short", mayRequest(true), search, 0, nil)
	if len(cards) != 1 || cards[0].TMDBID != 3 {
		t.Fatalf("cards = %+v, want only the long title: no runtime filter, but no library or tmdb-less items", cards)
	}

	// The same runtime limit in the open path keeps the request card too.
	h := newOpen(t, &fakeModel{understand: understandAs(Filters{Query: "short", RuntimeMax: 30})})
	id := h.missRound1("something short")
	v := h.answer(id, requestWorld{status: mayRequest(true), requests: search.Items}.result)
	if len(v.Cards) != 1 || v.Cards[0].TMDBID != 3 {
		t.Fatalf("answer = %+v, want the long title's Request card", v)
	}
}

func TestNotRequestableItems(t *testing.T) {
	no := false
	usedUp := toRequest(1, missingTitle)
	usedUp.Requestable, usedUp.NotRequestableReason = &no, "quota_exceeded"
	h := newOpen(t, pickAll())
	id := h.missRound1(missingTitle)
	v := h.answer(id, requestWorld{bySearch: map[string][]Item{"funny": {movie("c1", 90)}}, status: mayRequest(true), requests: []Item{usedUp}}.result)
	if cardIDs(v.Cards) != "c1" {
		t.Fatalf("cards = %+v, want only the library card", v.Cards)
	}
	if !strings.HasPrefix(v.Reply, replyQuotaUsed) {
		t.Fatalf("reply = %q, want it to start with %q", v.Reply, replyQuotaUsed)
	}

	// A title already waiting for approval still shows, with its state.
	pending := toRequest(2, missingTitle)
	pending.Requestable, pending.NotRequestableReason, pending.RequestState = &no, "quota_exceeded", "pending"
	cards, _ := RequestCards(missingTitle, mayRequest(true), Result{OK: true, Items: []Item{pending}}, 1, nil)
	if len(cards) != 1 || cards[0].RequestState != RequestWaiting {
		t.Fatalf("cards = %+v, want the pending title with waiting_for_approval", cards)
	}
}

func TestRequestStateOnCards(t *testing.T) {
	var items []Item
	for i, st := range []string{"pending", "approved", "processing", ""} {
		it := toRequest(i+1, missingTitle)
		it.RequestState = st
		items = append(items, it)
	}
	cards, _ := RequestCards(missingTitle, mayRequest(true), Result{OK: true, Items: items}, 0, nil)
	want := []string{RequestWaiting, RequestRequested, RequestRequested}
	if len(cards) != 3 {
		t.Fatalf("cards = %+v, want 3", cards)
	}
	for i, w := range want {
		if cards[i].RequestState != w {
			t.Errorf("card %d request_state = %q, want %q", i, cards[i].RequestState, w)
		}
		if cards[i].Reason != ReasonRequested {
			t.Errorf("card %d reason = %q, want %q", i, cards[i].Reason, ReasonRequested)
		}
	}
	cards, _ = RequestCards(missingTitle, mayRequest(true), Result{OK: true, Items: items[3:]}, 0, nil)
	if len(cards) != 1 || cards[0].RequestState != "" || cards[0].Reason != ReasonRequest {
		t.Fatalf("cards = %+v, want no request_state and the plain reason", cards)
	}
}

func TestAnswerKeepsAtMostMaxCards(t *testing.T) {
	var lib []Card
	for i := range MaxCards {
		lib = append(lib, Card{Kind: CardPlay, ItemID: string(rune('a' + i))})
	}
	o := openState{askedRequests: true, requestStatus: mayRequest(true), requestSearch: Result{OK: true, Items: []Item{toRequest(1, missingTitle)}}}
	reply, cards := withRequests(o, missingTitle, "Here.", lib, nil)
	if len(cards) != MaxCards || cards[0].Kind != CardRequest || cards[MaxCards-1].ItemID != "e" {
		t.Fatalf("cards = %+v, want the Request card and the first 5 library cards", cards)
	}
	if !strings.HasSuffix(reply, " Here.") {
		t.Fatalf("reply = %q, want the request sentence before the library reply", reply)
	}
}

// withGenres returns it with genres set.
func withGenres(it Item, genres ...string) Item {
	it.Genres = genres
	return it
}

// remember saves avoid as the profile's remembered genres to avoid, as a
// "Remember that" in an earlier conversation would have.
func (h *openHarness) remember(avoid ...string) {
	h.t.Helper()
	err := h.asker.Profiles.Update(context.Background(), h.o.UserID, h.o.ProfileID, func(e *profilestore.Entry) {
		e.Memory.AvoidGenres = avoid
	})
	if err != nil {
		h.t.Fatal(err)
	}
}

// scaryAndCalm is a request search with one unnamed horror title and one
// unnamed comedy.
var scaryAndCalm = []Item{withGenres(toRequest(1, "Scary One"), "Horror"), withGenres(toRequest(2, "Calm One"), "Comedy")}

func TestRememberedAvoidFiltersRequestCards(t *testing.T) {
	h := newOpen(t, pickAll())
	h.remember("Horror")
	id := h.missRound1("something to watch")
	v := h.answer(id, requestWorld{status: mayRequest(true), requests: scaryAndCalm}.result)
	if v.Status != StatusDone || len(v.Cards) != 1 || v.Cards[0].TMDBID != 2 {
		t.Fatalf("answer = %+v, want only the comedy's Request card", v)
	}
}

func TestChatAvoidFiltersRequestCards(t *testing.T) {
	h := newOpen(t, &fakeModel{understand: understandAs(Filters{Query: "funny", AvoidGenres: []string{"Horror"}})})
	id := h.missRound1("something funny, no horror")
	v := h.answer(id, requestWorld{status: mayRequest(true), requests: scaryAndCalm}.result)
	if v.Status != StatusDone || len(v.Cards) != 1 || v.Cards[0].TMDBID != 2 {
		t.Fatalf("answer = %+v, want only the comedy's Request card", v)
	}
}

func TestRequestCardGenreRules(t *testing.T) {
	exact := withGenres(toRequest(1, missingTitle), "Horror") // named, with an avoided genre
	noGenres := toRequest(2, "Unknown Genres")
	comedy := withGenres(toRequest(3, "A Comedy"), "Comedy")
	horror := withGenres(toRequest(4, "A Horror"), "horror")
	series := withGenres(toRequest(5, "A Series"), "Sci-Fi & Fantasy")
	search := Result{OK: true, Items: []Item{exact, noGenres, comedy, horror, series}}

	cards, _ := RequestCards(missingTitle, mayRequest(true), search, 0, []string{"Horror", "Science Fiction"})
	var got []int
	for _, c := range cards {
		got = append(got, c.TMDBID)
	}
	if len(got) != 2 || got[0] != 1 || got[1] != 3 {
		t.Fatalf("cards = %v, want the named horror title 1 and the comedy 3: no unknown genres, no horror, no Sci-Fi & Fantasy series", got)
	}

	// With nothing to avoid, a title with unknown genres still gets a card.
	cards, _ = RequestCards("something", mayRequest(true), Result{OK: true, Items: []Item{noGenres}}, 0, nil)
	if len(cards) != 1 {
		t.Fatalf("cards = %+v, want the title with unknown genres when nothing is avoided", cards)
	}
}

func TestModelDownRequestCardsUseRememberedAvoids(t *testing.T) {
	h := newOpen(t, nil)
	h.remember("Horror")
	id := h.start("something scary")
	// Round 1 finds only a horror title, which the remembered avoid drops,
	// so no library card is left and unnamed Request cards may show.
	h.answer(id, func(Step) Result { return Result{OK: true, Items: []Item{movie("w1", 90, "Horror")}} })
	v := h.answer(id, requestWorld{status: mayRequest(true), requests: scaryAndCalm}.result)
	if v.Status != StatusDone || len(v.Cards) != 1 || v.Cards[0].TMDBID != 2 {
		t.Fatalf("answer = %+v, want only the comedy's Request card", v)
	}
}
