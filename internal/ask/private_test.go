package ask

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// call is one model call as the model received it: everything the model
// client would put in its request, except the fixed list of genre names
// the model may choose from.
type call struct {
	Tool       string              `json:"tool"`
	Ask        string              `json:"ask"`
	Turns      []profilestore.Turn `json:"turns,omitempty"`
	Memory     profilestore.Memory `json:"memory"`
	Filters    *Filters            `json:"filters,omitempty"`
	Candidates []Candidate         `json:"candidates,omitempty"`
	Genres     []string            `json:"-"`
}

// recordingModel records every call it gets and answers from the test's
// functions. It stands where the cloud provider's request is built.
type recordingModel struct {
	mu         sync.Mutex
	calls      []call
	understand Understanding
	pick       func(c []Candidate) PickResult
}

func (m *recordingModel) Understand(_ context.Context, ask string, turns []profilestore.Turn, mem profilestore.Memory, genres []string, _ settings.Chattiness) (Understanding, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, call{Tool: "understand", Ask: ask, Turns: turns, Memory: mem, Genres: genres})
	return m.understand, nil
}

func (m *recordingModel) Pick(_ context.Context, ask string, f Filters, c []Candidate, _ settings.Chattiness) (PickResult, error) {
	m.mu.Lock()
	m.calls = append(m.calls, call{Tool: "pick", Ask: ask, Filters: &f, Candidates: slices.Clone(c)})
	m.mu.Unlock()
	if m.pick == nil {
		return PickResult{Reply: "Picked."}, nil
	}
	return m.pick(c), nil
}

func (m *recordingModel) recorded(t *testing.T) []call {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls)
}

// requests returns each recorded call as JSON, lowercased.
func (m *recordingModel) requests(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, c := range m.recorded(t) {
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.ToLower(string(raw)))
	}
	return out
}

func holderWith(t *testing.T, provider string, cloudPrivate bool) *settings.Holder {
	t.Helper()
	v, err := structpb.NewStruct(map[string]any{
		"provider": provider, "address": "https://provider.test", "cloud_private": cloudPrivate,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := &settings.Holder{}
	_ = h.Configure(context.Background(), []*pluginv1.ConfigEntry{{Key: settings.EntryKey, Value: v}})
	return h
}

// privateHarness is an open harness whose profile remembers Horror as a
// genre to avoid and Heist as a liked genre, running provider with
// cloud_private set as given.
func privateHarness(t *testing.T, provider string, cloudPrivate bool, m Model) *openHarness {
	t.Helper()
	h := newOpen(t, m)
	h.asker.Settings = holderWith(t, provider, cloudPrivate)
	err := h.asker.Profiles.Update(context.Background(), h.o.UserID, h.o.ProfileID, func(e *profilestore.Entry) {
		e.Memory = profilestore.Memory{AvoidGenres: []string{"Horror"}, Likes: []string{"Heist"}}
		e.SeenGenres = []string{"Horreur", "Heist"}
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// detailed is a candidate with every field the app sends.
func detailed(id, title string, genres ...string) Item {
	return Item{
		ItemID: "silo-item-" + id, TMDBID: 4242, MediaType: "movie", Title: title, Year: 2001,
		RuntimeMinutes: 100, Rating: "PG", Genres: genres, Overview: "Overview of " + title,
		PosterURL: "https://poster.test/" + id + ".jpg", RequestState: "available",
	}
}

// askThrough runs a new ask "something funny" to the end: round 1 finds no
// exact title, the model reads "funny", and search_catalog for "funny"
// returns cands. byKind answers the other steps of round 2.
func askThrough(t *testing.T, h *openHarness, cands []Item, byKind map[string][]Item) View {
	t.Helper()
	id := h.start("something funny")
	h.post(id, map[string][]Item{"something funny": {detailed("0", "Unrelated", "Comedy")}}, nil)
	return h.post(id, map[string][]Item{"funny": cands}, byKind)
}

func stepKinds(v View) []string {
	var out []string
	for _, s := range v.Steps {
		out = append(out, s.Kind)
	}
	return out
}

func TestCloudPrivateRequestHoldsOnlyAskAndCandidates(t *testing.T) {
	m := &recordingModel{
		understand: Understanding{Filters: Filters{Query: "funny"}},
		pick: func(c []Candidate) PickResult {
			return PickResult{Reply: "REPLY-MARKER from the first turn.", Picks: []Pick{{ItemID: c[0].ItemID, Reason: "Fun."}}}
		},
	}
	h := privateHarness(t, "openai", true, m)
	cands := []Item{detailed("1", "Paddington"), detailed("2", "Hot Fuzz", "Comedy")}
	first := askThrough(t, h, cands, nil)
	if first.Status != StatusDone {
		t.Fatalf("first ask = %+v, want done", first)
	}

	// A follow-up in the same conversation sees the first turn.
	job, err := h.asker.Start(context.Background(), h.o, "shorter please", first.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	h.post(job.ID, map[string][]Item{"funny": cands}, nil)

	reqs := m.requests(t)
	if len(reqs) != 4 {
		t.Fatalf("recorded %d calls, want understand and pick for each ask", len(reqs))
	}
	all := strings.Join(reqs, "\n")
	for _, want := range []string{"something funny", "shorter please", "paddington", "hot fuzz", "overview of hot fuzz"} {
		if !strings.Contains(all, want) {
			t.Fatalf("requests lack %q:\n%s", want, all)
		}
	}
	for _, banned := range []string{"horror", "heist", "silo-item-", "4242", "poster.test", "reply-marker", "available"} {
		if strings.Contains(all, banned) {
			t.Fatalf("requests hold %q:\n%s", banned, all)
		}
	}
	for _, c := range m.recorded(t) {
		if containsFold(c.Genres, "Horreur") {
			t.Fatalf("%s offered genre names from the profile's earlier results: %v", c.Tool, c.Genres)
		}
	}
}

func TestCloudPrivateOffSendsMemory(t *testing.T) {
	m := &recordingModel{understand: Understanding{Filters: Filters{Query: "funny"}}}
	h := privateHarness(t, "openai", false, m)
	askThrough(t, h, []Item{detailed("1", "Paddington")}, nil)
	all := strings.Join(m.requests(t), "\n")
	for _, want := range []string{"horror", "heist"} {
		if !strings.Contains(all, want) {
			t.Fatalf("requests lack the remembered %q with cloud_private off:\n%s", want, all)
		}
	}
}

func TestOllamaRequestKeepsProfileMemory(t *testing.T) {
	m := &recordingModel{understand: Understanding{Filters: Filters{Query: "funny"}}}
	h := privateHarness(t, "ollama", true, m)
	askThrough(t, h, []Item{detailed("1", "Paddington")}, nil)
	calls := m.recorded(t)
	if len(calls) == 0 || !slices.Contains(calls[0].Memory.AvoidGenres, "Horror") || !slices.Contains(calls[0].Memory.Likes, "Heist") {
		t.Fatalf("understand with ollama got memory %+v, want Horror and Heist", calls)
	}
}

func TestCloudPrivateSkipsHistorySteps(t *testing.T) {
	m := &recordingModel{understand: Understanding{Filters: Filters{Query: "funny"}}}
	h := privateHarness(t, "anthropic", true, m)
	id := h.start("something funny")
	v := h.post(id, map[string][]Item{"something funny": {detailed("0", "Unrelated")}}, nil)
	for _, k := range CloudPrivateSkips {
		if slices.Contains(stepKinds(v), k) {
			t.Fatalf("round 2 steps %v ask for %s", stepKinds(v), k)
		}
	}
	// The app posts a Watch Tonight result anyway, holding a series the
	// profile is halfway through.
	results := []Result{{StepID: fmtStep(v.Round, "watch-tonight"), OK: true, Items: []Item{detailed("9", "Half Watched Show")}}}
	for _, s := range v.Steps {
		results = append(results, Result{StepID: s.StepID, OK: true, Items: []Item{detailed("1", "Paddington")}})
	}
	if err := h.asker.SubmitResults(h.o, id, v.Round, results); err != nil {
		t.Fatal(err)
	}
	done := h.view(id)
	if strings.Contains(strings.Join(m.requests(t), "\n"), "half watched show") {
		t.Fatal("the in-progress title reached the cloud model")
	}
	for _, c := range done.Cards {
		if c.Title == "Half Watched Show" {
			t.Fatalf("cards %+v hold the in-progress title", done.Cards)
		}
	}
}

func fmtStep(round int, name string) string {
	return fmt.Sprintf("r%d-%s", round, name)
}

func TestCloudPrivateOffAsksHistorySteps(t *testing.T) {
	m := &recordingModel{understand: Understanding{Filters: Filters{Query: "funny"}}}
	h := privateHarness(t, "anthropic", false, m)
	id := h.start("something funny")
	v := h.post(id, map[string][]Item{"something funny": {detailed("0", "Unrelated")}}, nil)
	for _, k := range CloudPrivateSkips {
		if !slices.Contains(stepKinds(v), k) {
			t.Fatalf("round 2 steps %v lack %s with cloud_private off", stepKinds(v), k)
		}
	}
}

func TestCandidateLabelsMapBackToItems(t *testing.T) {
	m := &recordingModel{
		understand: Understanding{Filters: Filters{Query: "funny"}},
		pick: func([]Candidate) PickResult {
			return PickResult{Picks: []Pick{{ItemID: "c2", Reason: "The second one."}}}
		},
	}
	h := privateHarness(t, "groq", true, m)
	v := askThrough(t, h, []Item{detailed("1", "Paddington"), detailed("2", "Hot Fuzz"), detailed("3", "Clue")}, nil)
	if len(v.Cards) == 0 || v.Cards[0].ItemID != "silo-item-2" || v.Cards[0].Reason != "The second one." {
		t.Fatalf("cards = %+v, want Hot Fuzz first with the model's reason", v.Cards)
	}
	pick := m.recorded(t)[1]
	if pick.Candidates[1].ItemID != "c2" {
		t.Fatalf("pick candidates %+v, want labels", pick.Candidates)
	}
}

func TestUnknownLabelPickIsDropped(t *testing.T) {
	m := &recordingModel{
		understand: Understanding{Filters: Filters{Query: "funny"}},
		pick: func([]Candidate) PickResult {
			return PickResult{Picks: []Pick{
				{ItemID: "c99", Reason: "Unknown label."},
				{ItemID: "silo-item-2", Reason: "Raw id."},
				{ItemID: "Hot Fuzz", Reason: "A title."},
			}}
		},
	}
	h := privateHarness(t, "gemini", true, m)
	v := askThrough(t, h, []Item{detailed("1", "Paddington"), detailed("2", "Hot Fuzz"), detailed("3", "Clue"), detailed("4", "Up")}, nil)
	if len(v.Cards) != MinCards {
		t.Fatalf("cards = %+v, want %d topped-up cards", v.Cards, MinCards)
	}
	for _, c := range v.Cards {
		if strings.HasPrefix(c.Reason, "Unknown") || strings.HasPrefix(c.Reason, "Raw") || strings.HasPrefix(c.Reason, "A title") {
			t.Fatalf("card %+v kept a dropped pick's reason", c)
		}
	}
}

func TestCloudPrivateStillAppliesAvoidedGenres(t *testing.T) {
	m := &recordingModel{understand: Understanding{Filters: Filters{Query: "funny"}}}
	h := privateHarness(t, "openrouter", true, m)
	v := askThrough(t, h, []Item{detailed("1", "Scary Movie", "Horror"), detailed("2", "Hot Fuzz", "Comedy")}, nil)
	for _, c := range v.Cards {
		if c.Title == "Scary Movie" {
			t.Fatalf("cards %+v hold a Horror title the profile avoids", v.Cards)
		}
	}
	if len(v.Cards) == 0 {
		t.Fatal("no cards")
	}
}

// Edge case beyond the plan: with the history steps left out, an ask the
// model gives no search text for still searches the typed words.
func TestCloudPrivateWithoutQueryStillSearches(t *testing.T) {
	m := &recordingModel{understand: Understanding{}}
	h := privateHarness(t, "custom", true, m)
	id := h.start("something funny")
	v := h.post(id, map[string][]Item{"something funny": {detailed("0", "Unrelated")}}, nil)
	if len(v.Steps) != 1 || v.Steps[0].Kind != KindSearchCatalog || stepQuery(v.Steps[0]) != "something funny" {
		t.Fatalf("round 2 steps = %+v, want one search for the typed words", v.Steps)
	}
	done := h.post(id, map[string][]Item{"something funny": {detailed("1", "Paddington")}}, nil)
	if done.Status != StatusDone || len(done.Cards) != 1 {
		t.Fatalf("answer = %+v, want one card", done)
	}
}

// The owner turns on a private cloud provider after round 2's steps were
// chosen with For You and Watch Tonight. The pick request must still hold
// no title from those steps.
func TestPrivateTurnedOnMidAskDropsHistoryCandidates(t *testing.T) {
	m := &recordingModel{understand: Understanding{Filters: Filters{Query: "funny"}}}
	h := privateHarness(t, "openai", false, m)
	id := h.start("something funny")
	v := h.post(id, map[string][]Item{"something funny": {detailed("0", "Unrelated")}}, nil)
	if !slices.Contains(stepKinds(v), KindWatchTonight) || !slices.Contains(stepKinds(v), KindForYou) {
		t.Fatalf("round 2 steps %v, want the history steps while cloud_private is off", stepKinds(v))
	}

	h.asker.Settings = holderWith(t, "openai", true)
	done := h.post(id, map[string][]Item{"funny": {detailed("1", "Paddington")}}, map[string][]Item{
		KindWatchTonight: {detailed("9", "Half Watched Show")},
		KindForYou:       {detailed("8", "Recommended From History")},
	})
	if done.Status != StatusDone {
		t.Fatalf("ask = %+v, want done", done)
	}
	calls := m.recorded(t)
	pick := calls[len(calls)-1]
	if pick.Tool != "pick" {
		t.Fatalf("last call = %s, want pick", pick.Tool)
	}
	all := strings.Join(m.requests(t), "\n")
	for _, banned := range []string{"half watched show", "recommended from history"} {
		if strings.Contains(all, banned) {
			t.Fatalf("the private pick request holds %q:\n%s", banned, all)
		}
	}
	if len(pick.Candidates) != 1 || pick.Candidates[0].Title != "Paddington" {
		t.Fatalf("pick candidates = %+v, want only the search result", pick.Candidates)
	}
}

func TestPrivatePickWithOnlyHistoryCandidatesSendsNothing(t *testing.T) {
	m := &recordingModel{}
	cands := []Candidate{
		{Item: detailed("9", "Half Watched Show"), Source: SourceWatchTonight},
		{Item: detailed("8", "Recommended From History"), Source: SourceForYou},
	}
	res, err := Private(m, profilestore.Memory{}).Pick(context.Background(), "anything", Filters{}, cands, settings.ChattinessNormal)
	if err != nil || len(res.Picks) != 0 {
		t.Fatalf("Pick = %+v, %v, want no picks and no error", res, err)
	}
	if n := len(m.recorded(t)); n != 0 {
		t.Fatalf("the model got %d calls, want none", n)
	}
}
