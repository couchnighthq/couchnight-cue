// Package profilestore keeps what Cue remembers for one household profile:
// its lasting preferences ("no horror"), the genre names Cue has seen in its
// results, and its last few conversations.
//
// Everything for one profile is one JSON entry in Silo's instance state (a
// small encrypted key-value store Silo keeps for each plugin installation,
// limited to 256 keys of 256 KiB each). The key names the account and the
// profile together, "profile/<account id>/<profile id>", because Silo's
// profile ids repeat across accounts: profile "1" of one account and profile
// "1" of another are different people.
//
// The store reads and writes only through the two-method InstanceState
// interface. It never holds Silo's host client, whose catalog calls ignore a
// profile's limits.
package profilestore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Limits on one entry.
const (
	// MaxTurns is how many turns one conversation keeps; older turns go first.
	MaxTurns = 10
	// ConversationIdle is how long a conversation lives after its last turn.
	ConversationIdle = 24 * time.Hour
	// MaxEntryBytes is the entry size past which the oldest conversations are
	// dropped. Silo's limit per value is 256 KiB; this leaves room.
	MaxEntryBytes = 200 << 10
	// MaxGenres caps Memory.AvoidGenres and Memory.Likes.
	MaxGenres = 20
	// MaxSeenGenres caps Entry.SeenGenres.
	MaxSeenGenres = 100
	// updateAttempts is how many times Update tries to write before it gives
	// up on version conflicts.
	updateAttempts = 3
)

var (
	// ErrConflict means another write changed the key after it was read.
	ErrConflict = errors.New("profilestore: entry changed since it was read")
	// ErrKeyLimit means Silo's instance state holds as many keys as it allows,
	// so a new profile's entry cannot be created.
	ErrKeyLimit = errors.New("profilestore: instance state key limit reached")
)

// InstanceState is the part of Silo's instance state the store uses. Every
// value has a version that changes on each write; version 0 means no value.
type InstanceState interface {
	// Read returns the value under key and its version, or nil and 0 when
	// the key holds nothing.
	Read(ctx context.Context, key string) (value []byte, version int64, err error)
	// Write stores value only while key is still at expectedVersion (0: the
	// key must not exist yet) and returns the new version. It returns
	// ErrConflict when the version moved, and ErrKeyLimit when a new key
	// would pass Silo's key limit.
	Write(ctx context.Context, key string, value []byte, expectedVersion int64) (int64, error)
}

// Entry is everything Cue keeps for one account and profile.
type Entry struct {
	V             int            `json:"v"` // format version, 1
	Memory        Memory         `json:"memory"`
	SeenGenres    []string       `json:"seen_genres"`   // genre names seen in this profile's results, at most MaxSeenGenres
	Conversations []Conversation `json:"conversations"` // oldest first
}

// Memory is the profile's lasting preferences, as genre names.
type Memory struct {
	AvoidGenres []string `json:"avoid_genres"` // never show these; at most MaxGenres
	Likes       []string `json:"likes"`        // lean towards these; at most MaxGenres
}

// Conversation is one chat thread: an ask and its follow-ups.
//
// Avoid, Pending, Declined and OfferForget were added after the first
// entries were written; an older entry reads them as empty, so the entry
// format stays version 1. Each list holds at most MaxGenres names.
type Conversation struct {
	ID        string    `json:"id"` // random, made by Cue
	UpdatedAt time.Time `json:"updated_at"`
	Turns     []Turn    `json:"turns"` // oldest first, at most MaxTurns
	// Avoid is the genres the person said to leave out in this chat, pending
	// ones included. Every later ask in the chat leaves them out.
	Avoid []string `json:"avoid,omitempty"`
	// Pending is lasting preferences ("I never want horror") waiting for the
	// person to answer "Remember that". Until then they count for this chat
	// only. They are memory for privacy: a cloud model the owner marked
	// private never sees them.
	Pending Memory `json:"pending"`
	// Declined is the names the person answered "Just this time" to in this
	// chat. Cue does not offer to remember them again in this chat.
	Declined Memory `json:"declined"`
	// OfferForget is remembered genres to avoid that an ask in this chat
	// overrode ("something a little scary" with Horror remembered), waiting
	// for the person to answer "Forget it".
	OfferForget []string `json:"offer_forget,omitempty"`
}

// Turn is one ask and Cue's answer.
type Turn struct {
	At  time.Time `json:"at"`
	Ask string    `json:"ask"`
	// Filters is the ask's filters as the ask package wrote them. It stays raw
	// JSON so this package does not depend on the ask package.
	Filters json.RawMessage `json:"filters,omitempty"`
	Reply   string          `json:"reply"`
	Cards   []CardRef       `json:"cards"`
}

// CardRef names one card Cue showed.
type CardRef struct {
	ItemID string `json:"item_id"`
	Title  string `json:"title"`
}

// Conversation returns the conversation with id, or nil.
func (e *Entry) Conversation(id string) *Conversation {
	for i := range e.Conversations {
		if e.Conversations[i].ID == id {
			return &e.Conversations[i]
		}
	}
	return nil
}

// AddTurn appends t to conversation id, creating the conversation when the
// entry does not hold it.
func (e *Entry) AddTurn(id string, t Turn) {
	c := e.Conversation(id)
	if c == nil {
		e.Conversations = append(e.Conversations, Conversation{ID: id})
		c = &e.Conversations[len(e.Conversations)-1]
	}
	c.Turns = append(c.Turns, t)
	c.UpdatedAt = t.At
}

// AddSeenGenres adds the names not already in SeenGenres (case ignored), up
// to MaxSeenGenres.
func (e *Entry) AddSeenGenres(names []string) {
	e.SeenGenres = addNames(e.SeenGenres, names, MaxSeenGenres)
}

// Apply adds remember's genres to the memory and removes forget's. A genre
// to avoid that the person now likes leaves AvoidGenres, and the other way
// round, so the two lists never share a name.
func (m *Memory) Apply(remember, forget Memory) {
	m.AvoidGenres = removeNames(m.AvoidGenres, forget.AvoidGenres)
	m.AvoidGenres = removeNames(m.AvoidGenres, remember.Likes)
	m.Likes = removeNames(m.Likes, forget.Likes)
	m.Likes = removeNames(m.Likes, remember.AvoidGenres)
	m.AvoidGenres = addNames(m.AvoidGenres, remember.AvoidGenres, MaxGenres)
	m.Likes = addNames(m.Likes, remember.Likes, MaxGenres)
}

func hasName(list []string, name string) bool {
	return slices.ContainsFunc(list, func(s string) bool { return strings.EqualFold(s, name) })
}

func addNames(list, names []string, max int) []string {
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" || hasName(list, n) || len(list) >= max {
			continue
		}
		list = append(list, n)
	}
	return list
}

// capNames keeps the first MaxGenres names of list.
func capNames(list []string) []string {
	if len(list) > MaxGenres {
		return list[:MaxGenres]
	}
	return list
}

// AddNames returns list with the names it does not hold yet (case ignored)
// added, up to MaxGenres.
func AddNames(list, names []string) []string { return addNames(list, names, MaxGenres) }

// RemoveNames returns a copy of list without names (case ignored).
func RemoveNames(list, names []string) []string { return removeNames(list, names) }

func removeNames(list, names []string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(s string) bool { return hasName(names, s) })
}

// Store loads and saves profile entries.
type Store struct {
	state InstanceState
	// Now reads the time for conversation ages. New sets it to time.Now.
	Now func() time.Time
}

// New returns a store over s.
func New(s InstanceState) *Store {
	return &Store{state: s, Now: time.Now}
}

// Key is the instance-state key of one account and profile. Both ids are
// needed: Silo's profile ids repeat across accounts.
func Key(userID int, profileID string) string {
	return fmt.Sprintf("profile/%d/%s", userID, profileID)
}

// Load returns the entry of userID and profileID, or an empty entry when
// none is saved. Conversations idle past ConversationIdle are left out.
func (s *Store) Load(ctx context.Context, userID int, profileID string) (Entry, error) {
	e, _, err := s.read(ctx, Key(userID, profileID))
	if err != nil {
		return Entry{V: 1}, err
	}
	s.trim(&e)
	return e, nil
}

func (s *Store) read(ctx context.Context, key string) (Entry, int64, error) {
	raw, version, err := s.state.Read(ctx, key)
	if err != nil {
		return Entry{}, 0, err
	}
	e := Entry{V: 1}
	if version == 0 || len(raw) == 0 {
		return e, version, nil
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		// An unreadable entry starts over rather than blocking the profile.
		return Entry{V: 1}, version, nil
	}
	e.V = 1
	return e, version, nil
}

// Update reads the entry, applies fn, trims it, and writes it only if no
// other write changed it in between. On a conflict it reads again and calls
// fn again, so fn must be safe to repeat. After updateAttempts conflicts it
// returns ErrConflict and nothing is saved.
func (s *Store) Update(ctx context.Context, userID int, profileID string, fn func(*Entry)) error {
	key := Key(userID, profileID)
	for range updateAttempts {
		e, version, err := s.read(ctx, key)
		if err != nil {
			return err
		}
		fn(&e)
		s.trim(&e)
		raw, err := json.Marshal(e)
		if err != nil {
			return err
		}
		_, err = s.state.Write(ctx, key, raw, version)
		if !errors.Is(err, ErrConflict) {
			return err
		}
	}
	return ErrConflict
}

// trim drops conversations idle past ConversationIdle, keeps the last
// MaxTurns turns of each, and drops the oldest conversations while the entry
// is larger than MaxEntryBytes.
func (s *Store) trim(e *Entry) {
	now := s.Now()
	kept := e.Conversations[:0]
	for _, c := range e.Conversations {
		if now.Sub(c.UpdatedAt) >= ConversationIdle {
			continue
		}
		if len(c.Turns) > MaxTurns {
			c.Turns = c.Turns[len(c.Turns)-MaxTurns:]
		}
		c.Avoid, c.OfferForget = capNames(c.Avoid), capNames(c.OfferForget)
		c.Pending.AvoidGenres, c.Pending.Likes = capNames(c.Pending.AvoidGenres), capNames(c.Pending.Likes)
		c.Declined.AvoidGenres, c.Declined.Likes = capNames(c.Declined.AvoidGenres), capNames(c.Declined.Likes)
		kept = append(kept, c)
	}
	e.Conversations = kept
	// Conversations are kept oldest first by their last turn.
	slices.SortStableFunc(e.Conversations, func(a, b Conversation) int { return a.UpdatedAt.Compare(b.UpdatedAt) })
	for len(e.Conversations) > 0 {
		raw, err := json.Marshal(e)
		if err != nil || len(raw) <= MaxEntryBytes {
			return
		}
		e.Conversations = e.Conversations[1:]
	}
}
