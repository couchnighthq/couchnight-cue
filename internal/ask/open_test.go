package ask

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/couchnighthq/couchnight-cue/internal/cuelog"
	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// fakeModel answers Understand and Pick from the test's functions.
type fakeModel struct {
	mu         sync.Mutex
	understand func(ask string, mem profilestore.Memory, genres []string) (Understanding, error)
	pick       func(ctx context.Context, c []Candidate) (PickResult, error)
	gotGenres  []string
}

func (m *fakeModel) Understand(_ context.Context, ask string, _ []profilestore.Turn, mem profilestore.Memory, genres []string, _ settings.Chattiness) (Understanding, error) {
	m.mu.Lock()
	m.gotGenres = genres
	m.mu.Unlock()
	return m.understand(ask, mem, genres)
}

func (m *fakeModel) Pick(ctx context.Context, _ string, _ Filters, c []Candidate, _ settings.Chattiness) (PickResult, error) {
	if m.pick == nil {
		return PickResult{}, errors.New("no pick")
	}
	return m.pick(ctx, c)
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

func TestForgetRemovesPreference(t *testing.T) {
	m := &fakeModel{}
	h := newOpen(t, m)
	m.understand = func(string, profilestore.Memory, []string) (Understanding, error) {
		return Understanding{Remember: profilestore.Memory{AvoidGenres: []string{"Horror"}}}, nil
	}
	id := h.start("I never want horror")
	h.post(id, map[string][]Item{"I never want horror": {movie("1", 90)}}, nil)
	h.post(id, nil, map[string][]Item{KindForYou: {movie("2", 90)}})

	m.understand = func(_ string, mem profilestore.Memory, _ []string) (Understanding, error) {
		if !slices.Contains(mem.AvoidGenres, "Horror") {
			t.Errorf("memory = %+v, want Horror remembered", mem)
		}
		return Understanding{Forget: profilestore.Memory{AvoidGenres: []string{"horror"}}}, nil
	}
	id = h.start("horror is fine now")
	h.post(id, map[string][]Item{"horror is fine now": {movie("1", 90)}}, nil)
	v := h.post(id, nil, map[string][]Item{KindForYou: {movie("3", 90, "Horror")}})
	if len(v.Cards) != 1 || v.Cards[0].ItemID != "3" {
		t.Fatalf("cards = %+v, want the horror title once forgotten", v.Cards)
	}
	e, _ := h.asker.Profiles.Load(context.Background(), 1, "p1")
	if len(e.Memory.AvoidGenres) != 0 {
		t.Fatalf("memory = %+v, want Horror forgotten", e.Memory)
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

func titled(id, title string) Item {
	return Item{ItemID: id, MediaType: "movie", Title: title, RuntimeMinutes: 100}
}

// When the model fails, the word answer keeps only titles that hold a word
// of the ask. Silo's search also returns titles that merely look like the
// words; with none left, Cue says it did not understand and shows no cards.
func TestWordFallbackShowsNoUnrelatedCards(t *testing.T) {
	failing := &fakeModel{understand: func(string, profilestore.Memory, []string) (Understanding, error) {
		return Understanding{}, errors.New("unreadable")
	}}
	var buf strings.Builder
	h := newOpen(t, failing)
	h.asker.Log = cuelog.New(&buf)

	const owners = "what are the most recent movies released"
	id := h.start(owners)
	v := h.post(id, map[string][]Item{owners: {titled("1", "The Mosquito Coast"), titled("2", "Most Wanted"), titled("3", "Recess")}}, nil)
	if v.Status != StatusDone || len(v.Cards) != 0 || v.Reply != replyDidntCatch {
		t.Fatalf("answer = %+v, want done, no cards, %q", v, replyDidntCatch)
	}

	id = h.start("dragon adventures")
	v = h.post(id, map[string][]Item{"dragon adventures": {titled("1", "Dragonfly"), titled("2", "How to Train Your Dragon"), titled("3", "Paddington")}}, nil)
	if v.Status != StatusDone || cardIDs(v.Cards) != "2" || v.Reply != replyWordFallback || v.Cards[0].Reason != ReasonWords {
		t.Fatalf("answer = %+v, want only How to Train Your Dragon with the word reason", v)
	}

	log := buf.String()
	if !strings.Contains(log, `"reason":"understand_failed"`) || !strings.Contains(log, `"ask_id":"`+id+`"`) {
		t.Fatalf("log = %s, want the fallback reason and ask id", log)
	}
	for _, private := range []string{"recent", "dragon", "Dragon", "Paddington", "p1"} {
		if strings.Contains(log, private) {
			t.Errorf("log holds %q: %s", private, log)
		}
	}
}

func TestAskWords(t *testing.T) {
	for _, tc := range []struct {
		ask  string
		want string
	}{
		{"what are the most recent movies released", ""},
		{"what do you mean", ""},
		{"no it doesnt", ""},
		{"no it doesn't", ""},
		{"something funny under two hours", "funny,two,hours"},
		{"Toy Story 2", "toy,story,2"},
	} {
		if got := strings.Join(AskWords(tc.ask), ","); got != tc.want {
			t.Errorf("AskWords(%q) = %q, want %q", tc.ask, got, tc.want)
		}
	}
}

// A failed step logs its kind and error code; an error that is not a code
// is logged as "other".
func TestFailedStepIsLogged(t *testing.T) {
	var buf strings.Builder
	h := newOpen(t, &fakeModel{understand: understandAs(Filters{Query: "fun"})})
	h.asker.Log = cuelog.New(&buf)
	id := h.start("something fun")
	h.post(id, map[string][]Item{"something fun": {movie("1", 90)}}, nil)
	h.post(id, map[string][]Item{"fun": {movie("q1", 90)}}, nil, KindWatchTonight)
	log := buf.String()
	if !strings.Contains(log, `"@message":"step failed"`) || !strings.Contains(log, `"kind":"watch_tonight"`) || !strings.Contains(log, `"error_code":"unsupported_step"`) {
		t.Fatalf("log = %s, want the failed watch_tonight step", log)
	}
	if errorCode("Silo said: profile p1 can't see this") != "other" {
		t.Fatal("prose error was kept")
	}
}
