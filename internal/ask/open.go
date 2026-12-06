package ask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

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
// Cue's rules check every pick (check.go) and the job saves the turn and the
// chat's avoids and pending preferences (avoid.go) in the profile's entry
// before it ends.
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
	phaseRequest                // only the request steps, after understand failed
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
	notAGenre bool
	// askedRequests means round 2 held the request steps (request.go);
	// requestStatus and requestSearch are their results.
	askedRequests bool
	requestStatus Result
	requestSearch Result
	// conv is the conversation's saved state when the ask started; empty for
	// a new conversation. change is what this ask changes in it (avoid.go).
	conv   profilestore.Conversation
	change chatChange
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

	wg sync.WaitGroup
}

// Wait blocks until no background work runs. Tests use it.
func (a *Asker) Wait() { a.wg.Wait() }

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
// A chip's text ("Remember that") is answered at once, without the model
// (answerChip).
func (a *Asker) Start(ctx context.Context, o Owner, text, conversationID string) (*Job, error) {
	if chip, ok := ChipOf(text); ok {
		return a.answerChip(ctx, o, text, conversationID, chip)
	}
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
	conv := *entry.Conversation(conversationID)
	turns := conv.Turns
	if len(turns) > maxRememberedTurns {
		turns = turns[len(turns)-maxRememberedTurns:]
	}
	thinking := false
	_ = a.Jobs.Advance(o, job.ID, func(j *Job) error {
		j.open.turns, j.open.mem, j.open.seen, j.open.loaded = turns, entry.Memory, entry.SeenGenres, true
		j.open.conv = conv
		thinking = j.status == StatusThinking
		return nil
	})
	if thinking {
		a.background(func() { a.understand(o, job.ID) })
	}
	return job, nil
}

// answerChip answers chip in o's conversation conversationID with one save
// of the profile's entry, and returns an ask that is already done. With
// nothing waiting for the chip, Cue saves nothing and says so. In a
// conversation o's entry holds, the ask keeps that conversation's id, so the
// app stays in the chat. In any other conversation, including another
// account's or profile's, the ask gets a new id.
func (a *Asker) answerChip(ctx context.Context, o Owner, text, conversationID string, chip Chip) (*Job, error) {
	var entry profilestore.Entry
	held := false
	if conversationID != "" && a.Profiles != nil {
		e, err := a.Profiles.Load(ctx, o.UserID, o.ProfileID)
		if err == nil && e.Conversation(conversationID) != nil {
			entry, held = e, true
		}
	}
	if !held {
		return a.Jobs.CreateAnswered(o, text, "", replyNothingWaiting)
	}
	if !chip.waiting(entry.Conversation(conversationID)) {
		return a.Jobs.CreateAnswered(o, text, conversationID, replyNothingWaiting)
	}
	var reply string
	uctx, cancel := a.profileCtx(ctx)
	err := a.Profiles.Update(uctx, o.UserID, o.ProfileID, func(e *profilestore.Entry) {
		c := e.Conversation(conversationID)
		if !chip.waiting(c) {
			// Another ask answered it between the load and this save.
			reply = replyNothingWaiting
			return
		}
		reply = chip.resolve(e, c)
		e.AddTurn(conversationID, profilestore.Turn{At: a.Profiles.Now(), Ask: text, Reply: reply, Cards: []profilestore.CardRef{}})
	})
	cancel()
	var again []string
	if err != nil {
		// Nothing was saved, so the question still waits.
		reply, again = replyNotSaved, chipsFor(entry.Conversation(conversationID))
	}
	job, jerr := a.Jobs.CreateAnswered(o, text, conversationID, reply)
	if jerr == nil && len(again) > 0 {
		_ = a.Jobs.Advance(o, job.ID, func(j *Job) error { j.suggestions = again; return nil })
	}
	return job, jerr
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
		next = a.take(j, keepAsked(j.steps, results))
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
	// The request steps' results are kept apart: they are not library titles.
	library := results[:0:0]
	for _, r := range results {
		switch r.StepID {
		case stepRequestStatus:
			j.open.requestStatus = r
		case stepRequestSearch:
			j.open.requestSearch = r
		default:
			library = append(library, r)
		}
	}
	results = library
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
	case phaseRequest:
		j.status, j.steps = StatusThinking, nil
		return func() { a.wordAnswer(o, id) }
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
			// A new ask still gets its Request cards: one round of only the
			// request steps, then the word-search answer.
			_ = a.Jobs.Advance(o, id, func(j *Job) error {
				j.round++
				j.steps = RequestSteps(cleanedAsk(j.text))
				j.open.phase, j.open.askedRequests, j.status = phaseRequest, true, StatusNeedsSteps
				return nil
			})
			return
		}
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
	said, _ := KeepGenres(f.AvoidGenres, list)
	wants, _ := KeepGenres(f.Genres, list)
	f.Genres = wants
	var remember, forget profilestore.Memory
	var d1, d2 bool
	remember.AvoidGenres, d1 = KeepGenres(u.Remember.AvoidGenres, list)
	remember.Likes, d2 = KeepGenres(u.Remember.Likes, list)
	forget.AvoidGenres, _ = KeepGenres(u.Forget.AvoidGenres, list)
	forget.Likes, _ = KeepGenres(u.Forget.Likes, list)
	// A forget applies at once: to memory, to what is pending and to the
	// chat's avoids.
	mem := v.open.mem
	mem.AvoidGenres, mem.Likes = slices.Clone(mem.AvoidGenres), slices.Clone(mem.Likes)
	mem.Apply(profilestore.Memory{}, forget)
	conv := v.open.conv
	conv.Avoid = profilestore.RemoveNames(conv.Avoid, forget.AvoidGenres)
	conv.Pending = profilestore.Memory{
		AvoidGenres: profilestore.RemoveNames(conv.Pending.AvoidGenres, forget.AvoidGenres),
		Likes:       profilestore.RemoveNames(conv.Pending.Likes, forget.Likes),
	}
	// A lasting statement is not remembered yet: Cue offers it, and until
	// the person answers it counts for this chat only (avoid.go).
	offer := Offerable(remember, mem, &conv)
	chat := addNew(conv.Avoid, offer.AvoidGenres)
	// The hard list: remembered, this chat's and this ask's avoids, minus
	// what the ask wants. Liked genres, remembered or pending, only guide
	// the picks.
	var overridden []string
	f.AvoidGenres, overridden = Avoids(mem.AvoidGenres, chat, said, wants)
	f.Genres = addNew(slices.Clone(wants), mem.Likes)
	f.Genres = addNew(f.Genres, addNew(conv.Pending.Likes, offer.Likes))

	_ = a.Jobs.Advance(o, id, func(j *Job) error {
		j.Filters = f
		j.open.change = chatChange{avoid: addNew(slices.Clone(said), offer.AvoidGenres), wants: wants, forget: forget, offer: offer, overridden: overridden}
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
		if !j.open.followUp {
			j.steps = append(j.steps, RequestSteps(cleanedAsk(j.text))...)
			j.open.askedRequests = true
		}
		j.status = StatusNeedsSteps
		return nil
	})
}

var errNoModel = errors.New("ask: no model")

// cleanedAsk is the title an ask names, for the request search: the first
// of round 1's searches, which drops quotes and a leading "play".
func cleanedAsk(text string) string {
	return SearchQueries(text)[0]
}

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
// search results, minus the profile's remembered genres to avoid and the
// chat's avoids. The same list applies to the Request cards.
func (a *Asker) wordAnswer(o Owner, id string) {
	v, ok := a.view(o, id)
	if !ok {
		return
	}
	v.filters = Filters{AvoidGenres: addNew(slices.Clone(v.open.mem.AvoidGenres), v.open.conv.Avoid)}
	pool := map[Source][]Item{SourceSearch: v.words}
	cards := FallbackCards(mergeCandidates(pool, Item{}, v.filters), v.filters, a.chattiness())
	if len(cards) == 0 {
		a.finish(o, id, v, replyNothingFits, []Card{}, nil)
		return
	}
	a.finish(o, id, v, replyWordFallback, cards, nil)
}

// finish saves the turn, the chat's changes (avoid.go) and the seen genres
// in the profile's entry, then ends the ask. When the ask stated a lasting
// preference, the reply asks whether to remember it and the chips "Remember
// that" and "Just this time" replace the model's; when it overrode a
// remembered avoid, the reply offers to forget it with "Forget it". A
// failed save still ends the ask, without the questions, since nothing
// waits for an answer.
func (a *Asker) finish(o Owner, id string, v jobView, reply string, cards []Card, chips []string) {
	reply, cards = withRequests(v.open, cleanedAsk(v.text), reply, cards, v.filters.AvoidGenres)
	if a.Profiles != nil {
		asked := reply
		var askChips []string
		if offer := v.open.change.offer; !isEmpty(offer) {
			asked += " " + offerSentence(offer)
			askChips = append(askChips, string(ChipRemember), string(ChipJustThisTime))
		}
		// Cue asks about a genre once per chat: a name already waiting for
		// "Forget it" is not asked about again.
		if over := profilestore.RemoveNames(v.open.change.overridden, v.open.conv.OfferForget); len(over) > 0 {
			asked += " " + forgetSentence(over)
			askChips = append(askChips, string(ChipForget))
		}
		filters, _ := json.Marshal(v.filters)
		turn := profilestore.Turn{At: a.Profiles.Now(), Ask: v.text, Filters: filters, Reply: asked, Cards: []profilestore.CardRef{}}
		for _, c := range cards {
			turn.Cards = append(turn.Cards, profilestore.CardRef{ItemID: c.ItemID, Title: c.Title})
		}
		ctx, cancel := a.profileCtx(v.ctx)
		err := a.Profiles.Update(ctx, o.UserID, o.ProfileID, func(e *profilestore.Entry) {
			e.AddSeenGenres(v.open.genres)
			e.AddTurn(v.conv, turn)
			v.open.change.apply(e, e.Conversation(v.conv))
		})
		cancel()
		if err == nil && len(askChips) > 0 {
			reply, chips = asked, askChips
		}
	}
	if chips == nil {
		chips = []string{}
	}
	_ = a.Jobs.Advance(o, id, func(j *Job) error {
		j.status, j.reply, j.cards, j.suggestions, j.steps = StatusDone, reply, cards, chips, nil
		return nil
	})
}
