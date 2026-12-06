package ask

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Owner is the account and profile an ask belongs to. Both come only from
// the headers Silo sets (X-Silo-User-Id and X-Silo-Profile-Id), never from
// the request body. Silo's profile ids repeat across accounts (its
// user_profiles table is keyed by account and profile id together), so both
// are needed, the same pair Cue uses for other profile data.
type Owner struct {
	UserID    int
	ProfileID string
}

const (
	// JobTTL is how long an ask lives after it starts.
	JobTTL = 10 * time.Minute
	// MaxJobsPerOwner is how many asks one profile keeps; a new ask past it
	// drops the profile's oldest.
	MaxJobsPerOwner = 20
)

var (
	// ErrExpired means the ask does not exist for this owner: unknown id,
	// past JobTTL, dropped, or another owner's ask.
	ErrExpired = errors.New("ask expired")
	// ErrWrongRound means posted results are not for the ask's open round.
	ErrWrongRound = errors.New("wrong round")
	// ErrBadText means the ask text is empty or longer than MaxTextRunes.
	ErrBadText = errors.New("ask text must be 1 to 500 characters")
)

// Job is one ask. Get returns what the app sees as a View; the open path
// (open.go) changes a job only through Store.Advance.
type Job struct {
	ID             string
	ConversationID string

	// Filters are the model's reading of an open ask, set after the
	// understand call.
	Filters Filters
	// WordResults are round 1's search items, kept for the answer Cue gives
	// when the model cannot be used.
	WordResults []Item
	// Candidates are the merged, checked titles the model picked from, at
	// most MaxCandidates.
	Candidates []Candidate

	owner       Owner
	text        string
	created     time.Time
	status      Status
	round       int
	steps       []Step
	reply       string
	cards       []Card
	suggestions []string

	// ctx lives as long as the job; background model work runs under it,
	// not under the request that started it.
	ctx    context.Context
	cancel context.CancelFunc

	open openState // the open path's working state (open.go)
}

// ownerJobs holds one owner's asks, oldest first in order.
type ownerJobs struct {
	order []string
	jobs  map[string]*Job
}

// Store keeps ask jobs in memory. A plugin restart loses them, and the app
// then gets ask_expired. It is safe for concurrent use.
type Store struct {
	now func() time.Time

	mu     sync.Mutex
	owners map[Owner]*ownerJobs
}

// NewStore returns an empty store that reads the time from now.
func NewStore(now func() time.Time) *Store {
	return &Store{now: now, owners: map[Owner]*ownerJobs{}}
}

// newID returns 16 random bytes, hex-encoded.
func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Create starts an ask for o. Text that names no title after cleaning, such
// as "play", gives a job already done with the "Which title" reply and no
// steps. An empty conversationID gets a new one; a given one is kept as is.
func (s *Store) Create(o Owner, text, conversationID string) (*Job, error) {
	return s.create(o, text, conversationID, false, "")
}

// CreateFollowUp starts a follow-up ask in an existing conversation. It
// skips the word search: the job starts thinking, and the open path asks
// the model first. Text that names nothing ("play") ends as Create's does.
func (s *Store) CreateFollowUp(o Owner, text, conversationID string) (*Job, error) {
	return s.create(o, text, conversationID, true, "")
}

// CreateAnswered starts an ask that is already done with reply, with no
// cards, no chips and no steps. Cue answers a chip ("Remember that") this
// way, without the model. An empty conversationID gets a new one; a given
// one is kept as is.
func (s *Store) CreateAnswered(o Owner, text, conversationID, reply string) (*Job, error) {
	return s.create(o, text, conversationID, false, reply)
}

// create starts o's ask. A non-empty answer makes the job done with that
// reply.
func (s *Store) create(o Owner, text, conversationID string, followUp bool, answer string) (*Job, error) {
	text = strings.TrimSpace(text)
	if text == "" || utf8.RuneCountInString(text) > MaxTextRunes {
		return nil, ErrBadText
	}
	if conversationID == "" {
		conversationID = newID()
	}
	job := &Job{ID: newID(), ConversationID: conversationID, owner: o, text: text, created: s.now(), cards: []Card{}}
	job.ctx, job.cancel = context.WithCancel(context.Background())
	job.open.followUp = followUp
	switch {
	case answer != "":
		job.status, job.reply = StatusDone, answer
	case cleanTitle(text) == "":
		job.status, job.reply = StatusDone, replyWhichTitle
	case followUp:
		job.status = StatusThinking
	default:
		job.status, job.round, job.steps = StatusNeedsSteps, 1, SearchSteps(SearchQueries(text))
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	oj := s.owners[o]
	if oj == nil {
		oj = &ownerJobs{jobs: map[string]*Job{}}
		s.owners[o] = oj
	}
	for len(oj.order) >= MaxJobsPerOwner {
		oj.jobs[oj.order[0]].cancel()
		delete(oj.jobs, oj.order[0])
		oj.order = oj.order[1:]
	}
	oj.order = append(oj.order, job.ID)
	oj.jobs[job.ID] = job
	return job, nil
}

// sweepLocked drops every expired job, so the store does not grow without
// bound. The caller holds s.mu.
func (s *Store) sweepLocked() {
	now := s.now()
	for o, oj := range s.owners {
		kept := oj.order[:0]
		for _, id := range oj.order {
			if s.expired(oj.jobs[id], now) {
				oj.jobs[id].cancel()
				delete(oj.jobs, id)
			} else {
				kept = append(kept, id)
			}
		}
		oj.order = kept
		if len(oj.order) == 0 {
			delete(s.owners, o)
		}
	}
}

func (s *Store) expired(j *Job, now time.Time) bool {
	return !now.Before(j.created.Add(JobTTL))
}

// lookupLocked finds o's live job askID. The caller holds s.mu.
func (s *Store) lookupLocked(o Owner, askID string) (*Job, error) {
	oj := s.owners[o]
	if oj == nil {
		return nil, ErrExpired
	}
	j := oj.jobs[askID]
	if j == nil || s.expired(j, s.now()) {
		return nil, ErrExpired
	}
	return j, nil
}

// Get returns o's ask askID as the app sees it. It returns ErrExpired for an
// unknown id, an expired job, or another owner's job.
func (s *Store) Get(o Owner, askID string) (View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := s.lookupLocked(o, askID)
	if err != nil {
		return View{}, err
	}
	v := View{
		Status:         j.status,
		ConversationID: j.ConversationID,
		Reply:          j.reply,
		Cards:          append([]Card{}, j.cards...),
		Suggestions:    append([]string{}, j.suggestions...),
	}
	if j.status == StatusNeedsSteps {
		v.Round = j.round
		v.Steps = append([]Step(nil), j.steps...)
	}
	return v, nil
}

// Advance runs fn on o's job askID under the store's lock, so the routes and
// the background model work never change a job at the same time. It returns
// ErrExpired as Get does, or fn's error.
func (s *Store) Advance(o Owner, askID string, fn func(*Job) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := s.lookupLocked(o, askID)
	if err != nil {
		return err
	}
	return fn(j)
}
