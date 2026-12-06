package main

import (
	"context"
	"testing"
	"time"

	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtimehost"

	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
)

// versionlessHost is an older Silo that keeps no instance-state versions:
// versioned calls fail and plain writes overwrite.
type versionlessHost struct{ values map[string][]byte }

func (h *versionlessHost) ReadInstanceStateVersion(context.Context, string) (runtimehost.VersionedState, error) {
	return runtimehost.VersionedState{}, runtimehost.ErrInstanceStateUnversioned
}

func (h *versionlessHost) ReadInstanceState(_ context.Context, key string) ([]byte, bool, error) {
	v, ok := h.values[key]
	return v, ok, nil
}

func (h *versionlessHost) WriteInstanceStateIf(context.Context, string, []byte, int64) (int64, error) {
	return 0, runtimehost.ErrInstanceStateUnversioned
}

func (h *versionlessHost) WriteInstanceState(_ context.Context, key string, value []byte) error {
	h.values[key] = value
	return nil
}

func TestVersionlessSiloLoadsAndSavesMemory(t *testing.T) {
	host := &versionlessHost{values: map[string][]byte{}}
	store := profilestore.New(hostState{host: func() stateHost { return host }})
	ctx := context.Background()
	now := time.Now()

	err := store.Update(ctx, 7, "p1", func(e *profilestore.Entry) {
		e.Memory.AvoidGenres = []string{"Horror"}
		e.AddTurn("c1", profilestore.Turn{At: now, Ask: "no horror"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(ctx, 7, "p1", func(e *profilestore.Entry) {
		e.AddTurn("c1", profilestore.Turn{At: now, Ask: "shorter"})
	}); err != nil {
		t.Fatal(err)
	}
	e, err := store.Load(ctx, 7, "p1")
	if err != nil {
		t.Fatal(err)
	}
	if len(e.Memory.AvoidGenres) != 1 || e.Conversation("c1") == nil || len(e.Conversation("c1").Turns) != 2 {
		t.Fatalf("entry = %+v, want Horror remembered and both turns kept", e)
	}
}

func TestHostStateWithoutHost(t *testing.T) {
	s := hostState{host: func() stateHost { return nil }}
	if _, _, err := s.Read(context.Background(), "k"); err == nil {
		t.Fatal("Read without a host: no error")
	}
}
