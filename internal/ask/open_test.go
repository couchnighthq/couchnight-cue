package ask

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// fakeModel answers Understand and Pick from the test's functions, and
// counts the calls.
type fakeModel struct {
	mu         sync.Mutex
	understand func(ask string, mem profilestore.Memory, genres []string) (Understanding, error)
	pick       func(ctx context.Context, c []Candidate) (PickResult, error)
	gotGenres  []string
	gotFilters Filters // the filters of the last Pick call
	calls      int
}

func (m *fakeModel) Understand(_ context.Context, ask string, _ []profilestore.Turn, mem profilestore.Memory, genres []string, _ settings.Chattiness) (Understanding, error) {
	m.mu.Lock()
	m.gotGenres = genres
	m.calls++
	m.mu.Unlock()
	return m.understand(ask, mem, genres)
}

func (m *fakeModel) Pick(ctx context.Context, _ string, f Filters, c []Candidate, _ settings.Chattiness) (PickResult, error) {
	m.mu.Lock()
	m.gotFilters = f
	m.calls++
	m.mu.Unlock()
	if m.pick == nil {
		return PickResult{}, errors.New("no pick")
	}
	return m.pick(ctx, c)
}

func (m *fakeModel) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

type openHarness struct {
	t     *testing.T
	asker *Asker
	state *profilestore.FakeState
	o     Owner
}

func newOpen(t *testing.T, m Model) *openHarness {
	t.Helper()
	state := profilestore.NewFakeState()
	jobs, _ := newTestStore()
	a := &Asker{Jobs: jobs, Profiles: profilestore.New(state), Model: m, ModelTimeout: 200 * time.Millisecond}
	return &openHarness{t: t, asker: a, state: state, o: Owner{UserID: 1, ProfileID: "p1"}}
}

func (h *openHarness) view(id string) View {
	h.t.Helper()
	h.asker.Wait()
	v, err := h.asker.Jobs.Get(h.o, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return v
}

// post answers every step of the open round: steps of kind search_catalog
// whose query is in bySearch, and the other kinds from byKind.
func (h *openHarness) post(id string, bySearch map[string][]Item, byKind map[string][]Item, fail ...string) View {
	h.t.Helper()
	v := h.view(id)
	if v.Status != StatusNeedsSteps {
		h.t.Fatalf("status = %s (%s), want needs_steps", v.Status, v.Reply)
	}
	var rs []Result
	for _, st := range v.Steps {
		if slices.Contains(fail, st.Kind) {
			rs = append(rs, Result{StepID: st.StepID, OK: false, Error: "unsupported_step"})
			continue
		}
		items := byKind[st.Kind]
		if st.Kind == KindSearchCatalog {
			items = bySearch[stepQuery(st)]
		}
		rs = append(rs, Result{StepID: st.StepID, OK: true, Items: items})
	}
	if err := h.asker.SubmitResults(h.o, id, v.Round, rs); err != nil {
		h.t.Fatal(err)
	}
	return h.view(id)
}

func (h *openHarness) start(text string) string {
	h.t.Helper()
	job, err := h.asker.Start(context.Background(), h.o, text, "")
	if err != nil {
		h.t.Fatal(err)
	}
	return job.ID
}

func movie(id string, runtime int, genres ...string) Item {
	return Item{ItemID: id, MediaType: "movie", Title: "Film " + id, RuntimeMinutes: runtime, Genres: genres}
}

func understandAs(f Filters) func(string, profilestore.Memory, []string) (Understanding, error) {
	return func(string, profilestore.Memory, []string) (Understanding, error) {
		return Understanding{Filters: f}, nil
	}
}

func TestJobKeepsSearchText(t *testing.T) {
	h := newOpen(t, &fakeModel{understand: understandAs(Filters{Query: "funny"})})
	id := h.start("something funny")
	v := h.post(id, map[string][]Item{"something funny": {movie("1", 90)}}, nil)
	if v.Status != StatusNeedsSteps || v.Round != 2 {
		t.Fatalf("after round 1: %+v, want round 2", v)
	}
	var got Filters
	_ = h.asker.Jobs.Advance(h.o, id, func(j *Job) error { got = j.Filters; return nil })
	if got.Query != "funny" {
		t.Fatalf("Filters.Query = %q, want funny", got.Query)
	}
	if v.Steps[0].Kind != KindSearchCatalog || stepQuery(v.Steps[0]) != "funny" {
		t.Fatalf("round 2 steps = %+v, want a search for funny first", v.Steps)
	}
}

// seedChat saves conversation c and memory mem as the profile's entry, as
// earlier asks would have.
func (h *openHarness) seedChat(c profilestore.Conversation, mem profilestore.Memory) {
	h.t.Helper()
	c.UpdatedAt = time.Now()
	c.Turns = []profilestore.Turn{{At: c.UpdatedAt, Ask: "earlier ask", Reply: "Earlier reply.", Cards: []profilestore.CardRef{}}}
	err := h.asker.Profiles.Update(context.Background(), h.o.UserID, h.o.ProfileID, func(e *profilestore.Entry) {
		e.Memory = mem
		e.Conversations = append(e.Conversations, c)
	})
	if err != nil {
		h.t.Fatal(err)
	}
}

// startIn starts text in conversation conv.
func (h *openHarness) startIn(text, conv string) string {
	h.t.Helper()
	job, err := h.asker.Start(context.Background(), h.o, text, conv)
	if err != nil {
		h.t.Fatal(err)
	}
	return job.ID
}

// saved returns the profile's saved entry and conversation conv in it.
func (h *openHarness) saved(conv string) (profilestore.Entry, *profilestore.Conversation) {
	h.t.Helper()
	e, err := h.asker.Profiles.Load(context.Background(), h.o.UserID, h.o.ProfileID)
	if err != nil {
		h.t.Fatal(err)
	}
	return e, e.Conversation(conv)
}

func TestForgetRemovesPreference(t *testing.T) {
	m := &fakeModel{understand: func(string, profilestore.Memory, []string) (Understanding, error) {
		return Understanding{Forget: profilestore.Memory{AvoidGenres: []string{"horror", "Thriller"}}}, nil
	}}
	h := newOpen(t, m)
	// Horror is remembered; Thriller waits for "Remember that"; both are the
	// chat's avoids.
	h.seedChat(profilestore.Conversation{
		ID: "c1", Avoid: []string{"Horror", "Thriller"},
		Pending: profilestore.Memory{AvoidGenres: []string{"Thriller"}},
	}, profilestore.Memory{AvoidGenres: []string{"Horror"}})

	id := h.startIn("horror and thrillers are fine now", "c1")
	v := h.post(id, nil, map[string][]Item{KindForYou: {movie("3", 90, "Horror"), movie("4", 90, "Thriller")}})
	if cardIDs(v.Cards) != "3,4" {
		t.Fatalf("cards = %+v, want the horror and thriller titles once forgotten", v.Cards)
	}
	e, c := h.saved("c1")
	if len(e.Memory.AvoidGenres) != 0 || len(c.Pending.AvoidGenres) != 0 || len(c.Avoid) != 0 {
		t.Fatalf("memory = %+v, pending = %+v, chat avoids = %v; want all empty", e.Memory, c.Pending, c.Avoid)
	}
}

func TestChipWithNothingWaiting(t *testing.T) {
	m := &fakeModel{understand: understandAs(Filters{Query: "funny"})}
	h := newOpen(t, m)
	h.seedChat(profilestore.Conversation{ID: "c1"}, profilestore.Memory{})
	writes := h.state.Writes()
	for _, tc := range []struct{ text, conv, want string }{
		{"remember that!", "c1", "c1"},    // the profile's own chat keeps its id
		{" Just this time. ", "c1", "c1"}, // case, spaces and end punctuation ignored
		{"FORGET IT", "c1", "c1"},
		{"Remember that", "not-held", ""}, // a chat the profile does not hold: a new id
		{"Remember that", "", ""},
	} {
		v := h.view(h.startIn(tc.text, tc.conv))
		if v.Status != StatusDone || v.Reply != replyNothingWaiting || len(v.Cards) != 0 || len(v.Suggestions) != 0 {
			t.Errorf("%q in %q = %+v, want done with %q and no cards or chips", tc.text, tc.conv, v, replyNothingWaiting)
		}
		if tc.want != "" && v.ConversationID != tc.want {
			t.Errorf("%q in %q: conversation_id = %q, want %q", tc.text, tc.conv, v.ConversationID, tc.want)
		}
		if tc.want == "" && (v.ConversationID == "" || v.ConversationID == tc.conv) {
			t.Errorf("%q in %q: conversation_id = %q, want a new id", tc.text, tc.conv, v.ConversationID)
		}
	}
	if n := m.callCount(); n != 0 {
		t.Fatalf("the model got %d calls, want none", n)
	}
	if n := h.state.Writes() - writes; n != 0 {
		t.Fatalf("chips with nothing waiting wrote the entry %d times, want none", n)
	}
}

// offerHorror runs a new ask whose reading states "I never want horror"
// and returns its conversation id.
func offerHorror(h *openHarness, m *fakeModel) string {
	h.t.Helper()
	m.understand = func(string, profilestore.Memory, []string) (Understanding, error) {
		return Understanding{Remember: profilestore.Memory{AvoidGenres: []string{"Horror"}}}, nil
	}
	id := h.missRound1("I never want horror")
	v := h.post(id, nil, map[string][]Item{KindForYou: {movie("2", 90)}})
	if !slices.Equal(v.Suggestions, []string{string(ChipRemember), string(ChipJustThisTime)}) {
		h.t.Fatalf("answer = %+v, want the offer chips", v)
	}
	return v.ConversationID
}

func TestRememberChipSaveFails(t *testing.T) {
	m := &fakeModel{}
	h := newOpen(t, m)
	conv := offerHorror(h, m)
	h.state.ForceConflicts(3)
	v := h.view(h.startIn("Remember that", conv))
	if v.Reply != replyNotSaved || v.ConversationID != conv {
		t.Fatalf("answer = %+v, want %q in the same chat", v, replyNotSaved)
	}
	if !slices.Equal(v.Suggestions, []string{string(ChipRemember), string(ChipJustThisTime)}) {
		t.Fatalf("suggestions = %v, want the offer chips again", v.Suggestions)
	}
	e, c := h.saved(conv)
	if len(e.Memory.AvoidGenres) != 0 || !slices.Equal(c.Pending.AvoidGenres, []string{"Horror"}) {
		t.Fatalf("memory = %+v, pending = %+v; want nothing saved and Horror still pending", e.Memory, c.Pending)
	}
}

func TestPendingLikeGuidesChat(t *testing.T) {
	m := &fakeModel{understand: func(string, profilestore.Memory, []string) (Understanding, error) {
		return Understanding{Remember: profilestore.Memory{Likes: []string{"Comedy"}}}, nil
	}}
	h := newOpen(t, m)
	id := h.missRound1("I love comedies")
	v := h.post(id, nil, map[string][]Item{KindForYou: {movie("2", 90)}})
	if !strings.Contains(v.Reply, "Want me to remember that you like Comedy?") {
		t.Fatalf("reply = %q, want the offer to remember Comedy", v.Reply)
	}

	m.understand = understandAs(Filters{Query: "something"})
	id = h.startIn("something for tonight", v.ConversationID)
	h.post(id, nil, map[string][]Item{KindForYou: {movie("3", 90)}})
	m.mu.Lock()
	got := m.gotFilters.Genres
	m.mu.Unlock()
	if !slices.Contains(got, "Comedy") {
		t.Fatalf("the model's genres filter = %v, want the pending Comedy", got)
	}
	if e, _ := h.saved(v.ConversationID); len(e.Memory.Likes) != 0 {
		t.Fatalf("memory = %+v, want the pending like not saved", e.Memory)
	}
}

func TestNonGenrePreferenceNotSaved(t *testing.T) {
	h := newOpen(t, &fakeModel{understand: func(string, profilestore.Memory, []string) (Understanding, error) {
		return Understanding{Remember: profilestore.Memory{AvoidGenres: []string{"Adam Sandler"}}}, nil
	}, pick: func(_ context.Context, c []Candidate) (PickResult, error) {
		return PickResult{Picks: []Pick{{ItemID: c[0].ItemID, Reason: "Fun."}}, Reply: "Try this."}, nil
	}})
	id := h.start("no Adam Sandler ever")
	h.post(id, map[string][]Item{"no Adam Sandler ever": {movie("1", 90)}}, nil)
	v := h.post(id, nil, map[string][]Item{KindForYou: {movie("2", 90)}})
	if !strings.Contains(v.Reply, "only remember genres") {
		t.Fatalf("reply = %q, want the genres-only note", v.Reply)
	}
	e, _ := h.asker.Profiles.Load(context.Background(), 1, "p1")
	if len(e.Memory.AvoidGenres) != 0 {
		t.Fatalf("memory = %+v, want nothing saved", e.Memory)
	}
}

func TestSlowOrBadPickFallsBack(t *testing.T) {
	slow := func(ctx context.Context, _ []Candidate) (PickResult, error) {
		<-ctx.Done()
		return PickResult{}, ctx.Err()
	}
	bad := func(context.Context, []Candidate) (PickResult, error) {
		return PickResult{}, errors.New("tool output is not JSON")
	}
	for name, pick := range map[string]func(context.Context, []Candidate) (PickResult, error){"slow": slow, "bad": bad} {
		t.Run(name, func(t *testing.T) {
			h := newOpen(t, &fakeModel{understand: understandAs(Filters{Query: "fun", ReferenceTitle: "Arcane", RuntimeMax: 120}), pick: pick})
			id := h.start("fun like Arcane")
			h.post(id, map[string][]Item{"fun like Arcane": {movie("w", 90)}}, nil)
			arcane := Item{ItemID: "arc", MediaType: "tv", Title: "Arcane", Genres: []string{"Animation"}}
			v := h.post(id, map[string][]Item{"fun": {movie("q1", 90), movie("long", 200)}, "Arcane": {arcane}},
				map[string][]Item{KindWatchTonight: {movie("w1", 95)}, KindForYou: {movie("f1", 80)}})
			if v.Round != 3 || v.Steps[0].Kind != KindSimilar || v.Steps[0].Params["item_id"] != "arc" {
				t.Fatalf("round 3 = %+v, want similar for arc", v)
			}
			v = h.post(id, nil, map[string][]Item{KindSimilar: {movie("s1", 100), arcane}})
			if v.Status != StatusDone || len(v.Suggestions) != 0 {
				t.Fatalf("answer = %+v, want done with no chips", v)
			}
			want := []struct{ id, reason string }{{"s1", "Similar to Arcane."}, {"q1", ReasonWords}, {"w1", ReasonWatchTonight}, {"f1", ReasonForYou}}
			if len(v.Cards) != len(want) {
				t.Fatalf("cards = %+v, want %d", v.Cards, len(want))
			}
			for i, w := range want {
				if v.Cards[i].ItemID != w.id || v.Cards[i].Reason != w.reason {
					t.Errorf("card %d = %s %q, want %s %q", i, v.Cards[i].ItemID, v.Cards[i].Reason, w.id, w.reason)
				}
			}
		})
	}
}

func TestNoCandidatesReply(t *testing.T) {
	h := newOpen(t, &fakeModel{understand: understandAs(Filters{Query: "short", RuntimeMax: 30})})
	id := h.start("something very short")
	h.post(id, map[string][]Item{"something very short": {movie("1", 90)}}, nil)
	v := h.post(id, map[string][]Item{"short": {movie("2", 90)}}, map[string][]Item{KindForYou: {movie("3", 0)}})
	if v.Status != StatusDone || len(v.Cards) != 0 || v.Reply != replyNothingFits {
		t.Fatalf("answer = %+v, want done, no cards, %q", v, replyNothingFits)
	}
}

func TestFailedStepIsSkipped(t *testing.T) {
	h := newOpen(t, &fakeModel{understand: understandAs(Filters{Query: "fun"}), pick: func(_ context.Context, c []Candidate) (PickResult, error) {
		var p []Pick
		for _, x := range c {
			p = append(p, Pick{ItemID: x.ItemID, Reason: "Good."})
		}
		return PickResult{Picks: p, Reply: "Here."}, nil
	}})
	id := h.start("something fun")
	h.post(id, map[string][]Item{"something fun": {movie("1", 90)}}, nil)
	v := h.post(id, map[string][]Item{"fun": {movie("q1", 90)}}, map[string][]Item{KindForYou: {movie("f1", 90)}, KindWatchTonight: {movie("w1", 90)}}, KindWatchTonight)
	if v.Status != StatusDone || cardIDs(v.Cards) != "q1,f1" {
		t.Fatalf("answer = %+v, want q1 and f1 without the failed step's title", v)
	}

	// When every candidate step fails, the ask fails with the retry reply.
	id = h.start("something fun")
	h.post(id, map[string][]Item{"something fun": {movie("1", 90)}}, nil)
	v = h.post(id, nil, nil, KindSearchCatalog, KindForYou, KindWatchTonight)
	if v.Status != StatusFailed {
		t.Fatalf("answer = %+v, want failed", v)
	}
}

// stuckState is an instance state whose every call waits until its caller
// gives up.
type stuckState struct{}

func (stuckState) Read(ctx context.Context, _ string) ([]byte, int64, error) {
	<-ctx.Done()
	return nil, 0, ctx.Err()
}

func (stuckState) Write(ctx context.Context, _ string, _ []byte, _ int64) (int64, error) {
	<-ctx.Done()
	return 0, ctx.Err()
}

func TestStuckProfileReadDoesNotHoldTheAsk(t *testing.T) {
	h := newOpen(t, &fakeModel{understand: understandAs(Filters{Query: "fun"})})
	h.asker.Profiles = profilestore.New(stuckState{})
	h.asker.ProfileTimeout = 50 * time.Millisecond
	id := h.start("something fun")
	start := time.Now()
	v := h.post(id, map[string][]Item{"something fun": {movie("1", 90)}}, nil)
	if v.Status != StatusNeedsSteps || v.Round != 2 {
		t.Fatalf("after a stuck profile read: %+v, want round 2", v)
	}
	v = h.post(id, map[string][]Item{"fun": {movie("2", 90)}}, nil)
	if v.Status != StatusDone || time.Since(start) > 2*time.Second {
		t.Fatalf("answer = %+v after %v, want done within the profile time limits", v, time.Since(start))
	}
}

// TestNoOfferWhenTurnNotSaved: when the ask's save fails, nothing is
// pending, so the reply does not ask whether to remember.
func TestNoOfferWhenTurnNotSaved(t *testing.T) {
	m := &fakeModel{understand: func(string, profilestore.Memory, []string) (Understanding, error) {
		return Understanding{Remember: profilestore.Memory{AvoidGenres: []string{"Horror"}}}, nil
	}}
	h := newOpen(t, m)
	id := h.missRound1("I never want horror")
	h.state.ForceConflicts(3)
	v := h.post(id, nil, map[string][]Item{KindForYou: {movie("2", 90), movie("3", 90, "Horror")}})
	if strings.Contains(v.Reply, "remember") || len(v.Suggestions) != 0 {
		t.Fatalf("answer = %+v, want no offer and no chips", v)
	}
	if cardIDs(v.Cards) != "2" {
		t.Fatalf("cards = %+v, want the stated avoid still applied to this answer", v.Cards)
	}
}
