package profilestore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func testStore() (*Store, *FakeState, *time.Time) {
	f := NewFakeState()
	s := New(f)
	now := time.Date(2026, 12, 6, 20, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	return s, f, &now
}

func TestKeyNamesAccountAndProfile(t *testing.T) {
	if got := Key(7, "p1"); got != "profile/7/p1" {
		t.Fatalf("Key(7, p1) = %q, want profile/7/p1", got)
	}
	if Key(7, "p1") == Key(8, "p1") || Key(7, "p1") == Key(7, "p2") {
		t.Fatal("Key ignores the account or the profile")
	}
}

func TestUpdateTrimsEntry(t *testing.T) {
	s, _, now := testStore()
	ctx := context.Background()

	// A conversation idle for 24 hours is dropped; one 23 hours old stays.
	err := s.Update(ctx, 1, "p", func(e *Entry) {
		e.AddTurn("old", Turn{At: now.Add(-24 * time.Hour), Ask: "old"})
		e.AddTurn("recent", Turn{At: now.Add(-23 * time.Hour), Ask: "recent"})
		for i := range MaxTurns + 3 {
			e.AddTurn("long", Turn{At: now.Add(time.Duration(i-20) * time.Minute), Ask: fmt.Sprint(i)})
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	e, err := s.Load(ctx, 1, "p")
	if err != nil {
		t.Fatal(err)
	}
	if e.Conversation("old") != nil || e.Conversation("recent") == nil {
		t.Fatalf("conversations = %+v, want old dropped and recent kept", e.Conversations)
	}
	long := e.Conversation("long")
	if long == nil || len(long.Turns) != MaxTurns || long.Turns[0].Ask != "3" {
		t.Fatalf("long conversation = %+v, want its last %d turns starting at 3", long, MaxTurns)
	}

	// Past MaxEntryBytes the oldest conversations go first.
	big := strings.Repeat("x", 30<<10)
	err = s.Update(ctx, 1, "p", func(e *Entry) {
		for i := range 10 {
			e.AddTurn(fmt.Sprintf("big-%d", i), Turn{At: now.Add(time.Duration(i) * time.Second), Ask: big})
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	e, _ = s.Load(ctx, 1, "p")
	if e.Conversation("recent") != nil || e.Conversation("big-0") != nil {
		t.Fatal("the oldest conversations were kept past the size limit")
	}
	if e.Conversation("big-9") == nil {
		t.Fatal("the newest conversation was dropped")
	}
}

func TestUpdateRetriesConflicts(t *testing.T) {
	s, f, _ := testStore()
	ctx := context.Background()
	calls := 0
	f.ForceConflicts(2)
	err := s.Update(ctx, 1, "p", func(e *Entry) {
		calls++
		e.Memory.AvoidGenres = []string{"Horror"}
	})
	if err != nil || calls != 3 {
		t.Fatalf("Update after two conflicts = %v with %d calls, want nil and 3", err, calls)
	}

	f.ForceConflicts(3)
	err = s.Update(ctx, 1, "p", func(e *Entry) { e.Memory.AvoidGenres = []string{"Comedy"} })
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("Update after three conflicts = %v, want ErrConflict", err)
	}
	e, _ := s.Load(ctx, 1, "p")
	if len(e.Memory.AvoidGenres) != 1 || e.Memory.AvoidGenres[0] != "Horror" {
		t.Fatalf("memory = %+v, want the first update only", e.Memory)
	}

	f.SetMaxKeys(1)
	if err := s.Update(ctx, 2, "p", func(e *Entry) {}); !errors.Is(err, ErrKeyLimit) {
		t.Fatalf("Update of a new key past the limit = %v, want ErrKeyLimit", err)
	}
}

func TestMemoryApply(t *testing.T) {
	m := Memory{AvoidGenres: []string{"Horror"}, Likes: []string{"Comedy"}}
	m.Apply(Memory{AvoidGenres: []string{"comedy", "War"}, Likes: []string{"horror"}}, Memory{})
	if strings.Join(m.AvoidGenres, ",") != "comedy,War" || strings.Join(m.Likes, ",") != "horror" {
		t.Fatalf("memory = %+v, want a genre to move between the lists", m)
	}
	m.Apply(Memory{}, Memory{AvoidGenres: []string{"WAR"}})
	if strings.Join(m.AvoidGenres, ",") != "comedy" {
		t.Fatalf("avoid = %v, want War forgotten", m.AvoidGenres)
	}
}

// An ask reads the entry, a settings save writes it, and then the ask
// writes. On a store that keeps versions the ask's write conflicts, Update
// reads again, and the saved chattiness survives next to the ask's turn.
func TestUpdateKeepsInterleavedBehavior(t *testing.T) {
	s, _, now := testStore()
	ctx := context.Background()
	calls := 0
	err := s.Update(ctx, 1, "p", func(e *Entry) {
		calls++
		if calls == 1 {
			// The settings save finishes while the ask is between its read
			// and its write.
			if err := s.Update(ctx, 1, "p", func(e *Entry) { e.Behavior.Chattiness = "brief" }); err != nil {
				t.Fatalf("settings save: %v", err)
			}
		}
		e.AddTurn("c1", Turn{At: *now, Ask: "something funny"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("the ask's change ran %d times, want 2 (one conflict, one retry)", calls)
	}
	e, err := s.Load(ctx, 1, "p")
	if err != nil {
		t.Fatal(err)
	}
	if e.Behavior.Chattiness != "brief" || e.Conversation("c1") == nil {
		t.Fatalf("entry = %+v, want brief kept and the ask's turn saved", e)
	}
}
