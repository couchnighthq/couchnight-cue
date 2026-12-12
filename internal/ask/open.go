package ask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/couchnighthq/couchnight-cue/internal/cuelog"
	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// The open path answers an ask that is not an exact title.
//
// A new ask starts with the exact-title word search (match.go, round 1).
// When that finds no exact match, Cue keeps the items, shows "thinking", and in the background asks
// the model to read the ask (understand). Its filters lead to a candidate
// round: search_catalog for the model's search text, for_you, watch_tonight,
// and a search for a named title ("like Arcane"). When that search finds the
// title, one more round asks for similar titles. Cue then merges and checks
// the candidates, and in the background asks the model to pick 3 to 6 (pick).
// Cue's rules check every pick (check.go) and the job saves the turn and any
// lasting preference in the profile's entry before it ends.
//
// A follow-up (an ask in a conversation the profile holds) skips the word
// search and asks the model first, with the conversation's recent turns.
//
// Each model call runs under the job's own context with its own time limit,
// so it never holds a route open past Silo's 10 second limit.

// DefaultModelTimeout is the limit on each model call.
const DefaultModelTimeout = 30 * time.Second

// DefaultProfileTimeout is the limit on each read or save of the profile's
// entry from the background work, so a stuck instance-state call cannot keep
// an ask thinking until it expires.
const DefaultProfileTimeout = 5 * time.Second

// Fixed replies of the open path.
const (
	replyNothingFits   = "Nothing in your library fits that right now."
	replyWordFallback  = "Here's what matches the words you typed."
	replyDidntCatch    = "I didn't catch that. Try naming a title, a mood or a genre."
	replyPickFallback  = "Here are some titles from your library that may fit."
	replyPicked        = "Here are a few picks from your library."
	noteGenresOnly     = "I can only remember genres, so I didn't save that preference."
	maxOverviewRunes   = 300
	maxRememberedTurns = 4 // turns of a conversation the model sees
)

// More step kinds the open path asks for.
const (
	KindForYou       = "for_you"
	KindWatchTonight = "watch_tonight"
	KindSimilar      = "similar"
)

// Understanding is the model's reading of an ask.
type Understanding struct {
	Filters Filters
	// Remember and Forget are lasting preferences the person stated ("I
	// never want horror", "horror is fine now"). A one-off ("not animated")
	// goes into Filters only.
	Remember, Forget profilestore.Memory
	// NotAGenre means the person stated a lasting preference that is not a
	// genre ("no Adam Sandler"), which Cue cannot remember.
	NotAGenre bool
}

// Model is the language model as the open path sees it. It only proposes:
// every caller checks what it returns. Each call gets its own time limit.
type Model interface {
	// Understand reads ask, with the conversation's recent turns and the
	// profile's memory, into filters. genres is the list it may choose
	// genre names from.
	Understand(ctx context.Context, ask string, turns []profilestore.Turn, mem profilestore.Memory, genres []string, c settings.Chattiness) (Understanding, error)
	// Pick chooses titles from candidates and words a reason for each.
	Pick(ctx context.Context, ask string, f Filters, candidates []Candidate, c settings.Chattiness) (PickResult, error)
}

// phase is which kind of round a job's open round is.
type phase int

const (
	phaseWords     phase = iota // round 1 word search of a new ask
	phaseCandidate              // for_you, watch_tonight and searches
	phaseSimilar                // similar titles of the named title
	phaseFallback               // a follow-up's word search after understand failed
)

// openState is a job's open-path working state. It changes only under the
// store's lock (Store.Advance).
type openState struct {
	followUp  bool
	phase     phase
	roles     map[string]Source // step id to the candidate source it feeds
	refStep   string            // step id of the named-title search
	pool      map[Source][]Item
	refItem   Item // the named title, once found
	turns     []profilestore.Turn
	mem       profilestore.Memory
	loaded    bool // turns, mem and seen hold the profile's entry
	seen      []string
	genres    []string // genre names seen in this ask's results
	remember  profilestore.Memory
	forget    profilestore.Memory
	notAGenre bool
}

// Asker runs asks: exact titles and the open path. Routes call Start and
// SubmitResults; everything else runs in the background.
type Asker struct {
	Jobs *Store
	// Profiles keeps each profile's memory and conversations. Nil means Cue
	// remembers nothing.
	Profiles *profilestore.Store
	// Model reads asks and picks titles. Nil means every open ask gets the
	// word-search answer.
	Model    Model
	Settings *settings.Holder
	// ModelTimeout is the limit on each model call; 0 means DefaultModelTimeout.
	ModelTimeout time.Duration
	// ProfileTimeout is the limit on each background read or save of the
	// profile's entry; 0 means DefaultProfileTimeout.
	ProfileTimeout time.Duration
	// Log gets a line for each failed step and each fallback answer, with
	// the ask id and never the ask text, titles or profile. Nil logs nothing.
	Log *slog.Logger

	wg sync.WaitGroup
}

// Wait blocks until no background work runs. Tests use it.
func (a *Asker) Wait() { a.wg.Wait() }

func (a *Asker) log() *slog.Logger { return cuelog.Or(a.Log) }

// logFailedSteps logs each step of j's open round that came back not ok, or
// did not come back, with its kind and the app's error code.
func (a *Asker) logFailedSteps(j *Job, results []Result) {
	for _, st := range j.steps {
		i := slices.IndexFunc(results, func(r Result) bool { return r.StepID == st.StepID })
		code := "missing"
		if i >= 0 {
			if results[i].OK {
				continue
			}
			code = errorCode(results[i].Error)
		}
		a.log().Warn("step failed", "ask_id", j.ID, "round", j.round, "kind", st.Kind, "error_code", code)
	}
}

// errorCode keeps a step error to the shape of a code ("silo_error"), so an
// app that sends prose cannot put it in the log.
func errorCode(s string) string {
	ok := s != "" && len(s) <= 40
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			ok = false
		}
	}
	if !ok {
		return "other"
	}
	return s
}

// logFallback logs why an ask is not answered the normal way and what it
// gets instead.
func (a *Asker) logFallback(id, reason, answer string) {
	a.log().Warn("ask falls back", "ask_id", id, "reason", reason, "answer", answer)
}

// failReason names a model failure for the log.
func failReason(step string, err error) string {
	if errors.Is(err, errNoModel) {
		return "no_model"
	}
	return step + "_failed"
}

func (a *Asker) chattiness() settings.Chattiness {
	if a.Settings == nil {
		return settings.ChattinessNormal
	}
	return a.Settings.Settings().Chattiness
}

func (a *Asker) background(fn func()) {
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		fn()
	}()
}

// Start creates o's ask. A conversationID that o's profile entry holds
// makes the ask a follow-up; any other conversationID, including one of
// another account or profile, starts a new conversation with a new id.
func (a *Asker) Start(ctx context.Context, o Owner, text, conversationID string) (*Job, error) {
	var entry profilestore.Entry
	held := false
	if conversationID != "" && a.Profiles != nil {
		e, err := a.Profiles.Load(ctx, o.UserID, o.ProfileID)
		if err == nil && e.Conversation(conversationID) != nil {
			entry, held = e, true
		}
	}
	if !held {
		job, err := a.Jobs.Create(o, text, "")
		return job, err
	}
	job, err := a.Jobs.CreateFollowUp(o, text, conversationID)
	if err != nil {
		return nil, err
	}
	turns := entry.Conversation(conversationID).Turns
	if len(turns) > maxRememberedTurns {
		turns = turns[len(turns)-maxRememberedTurns:]
	}
	thinking := false
	_ = a.Jobs.Advance(o, job.ID, func(j *Job) error {
		j.open.turns, j.open.mem, j.open.seen, j.open.loaded = turns, entry.Memory, entry.SeenGenres, true
		thinking = j.status == StatusThinking
		return nil
	})
	if thinking {
		a.background(func() { a.understand(o, job.ID) })
	}
	return job, nil
}

// SubmitResults takes the app's results for round. It returns ErrExpired as
// Get does, and ErrWrongRound when round is not the job's open round. Model
// work it starts runs in the background, so it returns at once.
func (a *Asker) SubmitResults(o Owner, askID string, round int, results []Result) error {
	var next func()
	err := a.Jobs.Advance(o, askID, func(j *Job) error {
		if j.status != StatusNeedsSteps || round != j.round {
			return ErrWrongRound
		}
		kept := keepAsked(j.steps, results)
		a.logFailedSteps(j, kept)
		next = a.take(j, kept)
		return nil
	})
	if err == nil && next != nil {
		a.background(next)
	}
	return err
}

// keepAsked returns the first result for each step Cue asked for.
func keepAsked(steps []Step, results []Result) []Result {
	var out []Result
	seen := map[string]bool{}
	for _, r := range results {
		if seen[r.StepID] || !slices.ContainsFunc(steps, func(s Step) bool { return s.StepID == r.StepID }) {
			continue
		}
		seen[r.StepID] = true
		out = append(out, r)
	}
	return out
}

// take records a round's results on j and moves it on. It runs under the
// store's lock and returns the background work to start, if any.
func (a *Asker) take(j *Job, results []Result) func() {
	o, id := j.owner, j.ID
	for _, r := range results {
		if r.OK {
			for _, it := range r.Items {
				j.open.genres = addNew(j.open.genres, it.Genres)
			}
		}
	}
	switch j.open.phase {
	case phaseWords, phaseFallback:
		out := Decide(j.steps, results)
		if out.Status == StatusFailed || (len(out.Cards) > 0 && j.open.phase == phaseWords) {
			j.status, j.reply, j.cards, j.steps = out.Status, out.Reply, out.Cards, nil
			return nil
		}
		j.WordResults = okItems(results)
		j.status, j.steps = StatusThinking, nil
		if j.open.phase == phaseFallback {
			return func() { a.wordAnswer(o, id) }
		}
		return func() { a.understand(o, id) }
	case phaseCandidate:
		anyOK := false
		for _, r := range results {
			if !r.OK {
				continue
			}
			anyOK = true
			if r.StepID == j.open.refStep {
				if m := ExactMatches(j.Filters.ReferenceTitle, r.Items); len(m) > 0 {
					j.open.refItem = itemOf(m[0], r.Items)
				}
				continue
			}
			src := j.open.roles[r.StepID]
			j.open.pool[src] = append(j.open.pool[src], r.Items...)
		}
		if !anyOK {
			j.status, j.reply, j.cards, j.steps = StatusFailed, replySearchFailed, []Card{}, nil
			return nil
		}
		if j.open.refItem.ItemID != "" && j.round < MaxRounds {
			j.round++
			sid := fmt.Sprintf("r%d-similar", j.round)
			j.steps = []Step{{StepID: sid, Kind: KindSimilar, Params: map[string]any{"item_id": j.open.refItem.ItemID}}}
			j.open.phase, j.open.roles = phaseSimilar, map[string]Source{sid: SourceSimilar}
			return nil
		}
	case phaseSimilar:
		for _, r := range results {
			if r.OK {
				j.open.pool[SourceSimilar] = append(j.open.pool[SourceSimilar], r.Items...)
			}
		}
	}
	j.status, j.steps = StatusThinking, nil
	return func() { a.pick(o, id) }
}

func itemOf(c Card, items []Item) Item {
	for _, it := range items {
		if it.ItemID == c.ItemID {
			return it
		}
	}
	return Item{ItemID: c.ItemID, Title: c.Title}
}

func okItems(results []Result) []Item {
	var out []Item
	for _, r := range results {
		if r.OK {
			out = append(out, r.Items...)
		}
	}
	return out
}

func addNew(list, names []string) []string {
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" && !containsFold(list, n) {
			list = append(list, n)
		}
	}
	return list
}

// jobView is what the background work reads from a job.
type jobView struct {
	ctx     context.Context
	text    string
	conv    string
	filters Filters
	words   []Item
	open    openState
}

func (a *Asker) view(o Owner, id string) (jobView, bool) {
	var v jobView
	err := a.Jobs.Advance(o, id, func(j *Job) error {
		v = jobView{ctx: j.ctx, text: j.text, conv: j.ConversationID, filters: j.Filters, words: slices.Clone(j.WordResults), open: j.open}
		v.open.pool = map[Source][]Item{}
		for k, items := range j.open.pool {
			v.open.pool[k] = slices.Clone(items)
		}
		return nil
	})
	return v, err == nil
}

func (a *Asker) profileCtx(parent context.Context) (context.Context, context.CancelFunc) {
	d := a.ProfileTimeout
	if d <= 0 {
		d = DefaultProfileTimeout
	}
	return context.WithTimeout(parent, d)
}

func (a *Asker) modelCtx(parent context.Context) (context.Context, context.CancelFunc) {
	d := a.ModelTimeout
	if d <= 0 {
		d = DefaultModelTimeout
	}
	return context.WithTimeout(parent, d)
}

// understand asks the model to read the ask, then opens the candidate
// round. When the model fails, a new ask answers from its word search and a
// follow-up asks for one word search.
func (a *Asker) understand(o Owner, id string) {
	v, ok := a.view(o, id)
	if !ok {
		return
	}
	if !v.open.loaded && a.Profiles != nil {
		// A new conversation has no turns; only memory and seen genres count.
		ctx, cancel := a.profileCtx(v.ctx)
		if e, err := a.Profiles.Load(ctx, o.UserID, o.ProfileID); err == nil {
			v.open.mem, v.open.seen = e.Memory, e.SeenGenres
		}
		cancel()
		_ = a.Jobs.Advance(o, id, func(j *Job) error {
			j.open.mem, j.open.seen, j.open.loaded = v.open.mem, v.open.seen, true
			return nil
		})
	}
	list := GenreList(v.open.seen, v.open.genres)

	var u Understanding
	err := errNoModel
	if a.Model != nil {
		ctx, cancel := a.modelCtx(v.ctx)
		u, err = a.Model.Understand(ctx, v.text, v.open.turns, v.open.mem, list, a.chattiness())
		cancel()
	}
	if err != nil {
		if !v.open.followUp {
			a.logFallback(id, failReason("understand", err), "word_results")
			a.wordAnswer(o, id)
			return
		}
		a.logFallback(id, failReason("understand", err), "word_search")
		_ = a.Jobs.Advance(o, id, func(j *Job) error {
			j.round++
			j.steps = SearchSteps(SearchQueries(j.text))
			j.open.phase, j.status = phaseFallback, StatusNeedsSteps
			return nil
		})
		return
	}

	f := u.Filters
	f.Query = strings.TrimSpace(f.Query)
	f.ReferenceTitle = strings.TrimSpace(f.ReferenceTitle)
	f.RuntimeMin, f.RuntimeMax = max(f.RuntimeMin, 0), max(f.RuntimeMax, 0)
	f.AvoidGenres, _ = KeepGenres(f.AvoidGenres, list)
	f.Genres, _ = KeepGenres(f.Genres, list)
	var remember, forget profilestore.Memory
	var d1, d2 bool
	remember.AvoidGenres, d1 = KeepGenres(u.Remember.AvoidGenres, list)
	remember.Likes, d2 = KeepGenres(u.Remember.Likes, list)
	forget.AvoidGenres, _ = KeepGenres(u.Forget.AvoidGenres, list)
	forget.Likes, _ = KeepGenres(u.Forget.Likes, list)
	mem := v.open.mem
	mem.AvoidGenres, mem.Likes = slices.Clone(mem.AvoidGenres), slices.Clone(mem.Likes)
	mem.Apply(remember, forget)
	f.AvoidGenres = addNew(f.AvoidGenres, mem.AvoidGenres)
	f.Genres = addNew(f.Genres, mem.Likes)

	_ = a.Jobs.Advance(o, id, func(j *Job) error {
		j.Filters = f
		j.open.remember, j.open.forget = remember, forget
		j.open.notAGenre = u.NotAGenre || d1 || d2
		j.round++
		j.open.phase = phaseCandidate
		j.open.pool = map[Source][]Item{}
		j.open.roles = map[string]Source{}
		j.steps = nil
		add := func(name, kind string, src Source, params map[string]any) string {
			sid := fmt.Sprintf("r%d-%s", j.round, name)
			j.steps = append(j.steps, Step{StepID: sid, Kind: kind, Params: params})
			j.open.roles[sid] = src
			return sid
		}
		if f.Query != "" {
			add("search", KindSearchCatalog, SourceSearch, map[string]any{"query": f.Query})
		}
		add("for-you", KindForYou, SourceForYou, map[string]any{})
		add("watch-tonight", KindWatchTonight, SourceWatchTonight, map[string]any{})
		if f.ReferenceTitle != "" {
			j.open.refStep = add("reference", KindSearchCatalog, "", map[string]any{"query": f.ReferenceTitle})
		}
		j.status = StatusNeedsSteps
		return nil
	})
}

var errNoModel = errors.New("ask: no model")

// mergeCandidates merges the pool in the order similar, search, watch
// tonight, for you; drops items without item_id, repeats and the named
// title itself; applies the hard filters; and keeps MaxCandidates.
func mergeCandidates(pool map[Source][]Item, ref Item, f Filters) []Candidate {
	var out []Candidate
	seen := map[string]bool{ref.ItemID: ref.ItemID != ""}
	for _, src := range []Source{SourceSimilar, SourceSearch, SourceWatchTonight, SourceForYou} {
		for _, it := range pool[src] {
			if it.ItemID == "" || seen[it.ItemID] {
				continue
			}
			seen[it.ItemID] = true
			out = append(out, Candidate{Item: it, Source: src, Like: ref.Title})
		}
	}
	out = HardFilter(out, f)
	if len(out) > MaxCandidates {
		out = out[:MaxCandidates]
	}
	return out
}

// pick asks the model to choose from the checked candidates and ends the ask.
func (a *Asker) pick(o Owner, id string) {
	v, ok := a.view(o, id)
	if !ok {
		return
	}
	cands := mergeCandidates(v.open.pool, v.open.refItem, v.filters)
	_ = a.Jobs.Advance(o, id, func(j *Job) error { j.Candidates = cands; return nil })
	ch := a.chattiness()
	if len(cands) == 0 {
		a.finish(o, id, v, replyNothingFits, []Card{}, nil)
		return
	}
	var res PickResult
	err := errNoModel
	if a.Model != nil {
		ctx, cancel := a.modelCtx(v.ctx)
		res, err = a.Model.Pick(ctx, v.text, v.filters, cands, ch)
		cancel()
	}
	var reply string
	var cards []Card
	var chips []string
	if err != nil {
		a.logFallback(id, failReason("pick", err), "candidates_in_order")
		reply, cards = replyPickFallback, FallbackCards(cands, v.filters, ch)
	} else {
		cards = CheckPicks(res.Picks, cands, v.filters, ch)
		reply = CutReply(res.Reply, ch)
		if reply == "" {
			reply = replyPicked
		}
		chips = CleanSuggestions(res.Suggestions)
	}
	if v.open.notAGenre {
		reply += " " + noteGenresOnly
	}
	a.finish(o, id, v, reply, cards, chips)
}

// wordAnswer ends an ask the model could not read: up to MaxCards word
// search results whose title holds a word of the ask (TitleHasAskWord),
// minus the profile's remembered genres to avoid. Silo's search also finds
// titles that only look like the words, so without that check the answer
// showed titles that have nothing to do with the ask. With no such title,
// Cue says it did not understand rather than show none or unrelated ones.
func (a *Asker) wordAnswer(o Owner, id string) {
	v, ok := a.view(o, id)
	if !ok {
		return
	}
	words := AskWords(v.text)
	var kept []Item
	for _, it := range v.words {
		if TitleHasAskWord(it.Title, words) {
			kept = append(kept, it)
		}
	}
	pool := map[Source][]Item{SourceSearch: kept}
	cards := FallbackCards(mergeCandidates(pool, Item{}, Filters{AvoidGenres: v.open.mem.AvoidGenres}), Filters{AvoidGenres: v.open.mem.AvoidGenres}, a.chattiness())
	if len(cards) == 0 {
		a.log().Info("word answer has no title with a word of the ask", "ask_id", id, "results", len(v.words), "ask_words", len(words))
		a.finish(o, id, v, replyDidntCatch, []Card{}, nil)
		return
	}
	a.finish(o, id, v, replyWordFallback, cards, nil)
}

// finish saves the turn, the stated preferences and the seen genres in the
// profile's entry, then ends the ask. A failed save still ends the ask.
func (a *Asker) finish(o Owner, id string, v jobView, reply string, cards []Card, chips []string) {
	if a.Profiles != nil {
		filters, _ := json.Marshal(v.filters)
		turn := profilestore.Turn{At: a.Profiles.Now(), Ask: v.text, Filters: filters, Reply: reply, Cards: []profilestore.CardRef{}}
		for _, c := range cards {
			turn.Cards = append(turn.Cards, profilestore.CardRef{ItemID: c.ItemID, Title: c.Title})
		}
		ctx, cancel := a.profileCtx(v.ctx)
		_ = a.Profiles.Update(ctx, o.UserID, o.ProfileID, func(e *profilestore.Entry) {
			e.Memory.Apply(v.open.remember, v.open.forget)
			e.AddSeenGenres(v.open.genres)
			e.AddTurn(v.conv, turn)
		})
		cancel()
	}
	if chips == nil {
		chips = []string{}
	}
	_ = a.Jobs.Advance(o, id, func(j *Job) error {
		j.status, j.reply, j.cards, j.suggestions, j.steps = StatusDone, reply, cards, chips, nil
		return nil
	})
}
