package ask

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// clock is a test clock that only moves when the test moves it.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newTestStore() (*Store, *clock) {
	c := &clock{t: time.Date(2026, 12, 6, 20, 0, 0, 0, time.UTC)}
	return NewStore(c.now), c
}

func TestJobExpires(t *testing.T) {
	s, c := newTestStore()
	o := Owner{UserID: 1, ProfileID: "p1"}
	job, err := s.Create(o, "The Incredibles", "")
	if err != nil {
		t.Fatal(err)
	}

	c.t = c.t.Add(JobTTL - time.Second)
	if _, err := s.Get(o, job.ID); err != nil {
		t.Fatalf("Get just before expiry: %v", err)
	}

	c.t = c.t.Add(time.Second)
	if _, err := s.Get(o, job.ID); !errors.Is(err, ErrExpired) {
		t.Fatalf("Get at expiry = %v, want ErrExpired", err)
	}
	if err := s.Advance(o, job.ID, func(*Job) error { return nil }); !errors.Is(err, ErrExpired) {
		t.Fatalf("Advance at expiry = %v, want ErrExpired", err)
	}
}

func TestPerProfileCap(t *testing.T) {
	s, c := newTestStore()
	a := Owner{UserID: 1, ProfileID: "p1"}
	sameIDOtherAccount := Owner{UserID: 2, ProfileID: "p1"}
	otherProfile := Owner{UserID: 1, ProfileID: "p2"}

	keepB, _ := s.Create(sameIDOtherAccount, "Up", "")
	keepC, _ := s.Create(otherProfile, "Up", "")

	var ids []string
	for i := 0; i < MaxJobsPerOwner+1; i++ {
		c.t = c.t.Add(time.Second)
		job, err := s.Create(a, fmt.Sprintf("Title %d", i), "")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, job.ID)
	}
	if _, err := s.Get(a, ids[0]); !errors.Is(err, ErrExpired) {
		t.Fatalf("oldest job after the 21st ask: %v, want ErrExpired", err)
	}
	for _, id := range ids[1:] {
		if _, err := s.Get(a, id); err != nil {
			t.Fatalf("job %s: %v", id, err)
		}
	}
	if _, err := s.Get(sameIDOtherAccount, keepB.ID); err != nil {
		t.Fatalf("other account's job was dropped: %v", err)
	}
	if _, err := s.Get(otherProfile, keepC.ID); err != nil {
		t.Fatalf("other profile's job was dropped: %v", err)
	}
}
