package ask_test

import (
	"context"
	"strings"
	"testing"

	"github.com/couchnighthq/couchnight-cue/internal/ask"
	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
	"github.com/couchnighthq/couchnight-cue/internal/provider/fakecloud"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// saveInGap wraps the model client. The first time its Pick runs, after
// the ask flow has decided whether the call is private and before the
// model client builds its provider, it plays the owner saving a private
// cloud provider: save runs once.
type saveInGap struct {
	inner ask.Model
	save  func()
}

func (g *saveInGap) Understand(ctx context.Context, text string, turns []profilestore.Turn, mem profilestore.Memory, genres []string, c settings.Chattiness) (ask.Understanding, error) {
	return g.inner.Understand(ctx, text, turns, mem, genres, c)
}

func (g *saveInGap) Pick(ctx context.Context, text string, f ask.Filters, cands []ask.Candidate, c settings.Chattiness) (ask.PickResult, error) {
	if g.save != nil {
		g.save()
		g.save = nil
	}
	return g.inner.Pick(ctx, text, f, cands, c)
}

// WithSettings keeps the gap in place when the ask flow binds the model to
// one settings snapshot.
func (g *saveInGap) WithSettings(s settings.Settings) ask.Model {
	return &saveInGap{inner: g.inner.(ask.SettingsBinder).WithSettings(s), save: g.save}
}

func TestSettingsSavedDuringModelCallNeverReachPrivateProvider(t *testing.T) {
	open := fakecloud.New("custom", fakecloud.Options{Models: []string{"local-model"}})
	defer open.Close()
	private := fakecloud.New("openai", fakecloud.Options{Models: []string{"gpt-test"}, Key: switchKey})
	defer private.Close()
	scriptAsks(open)
	scriptAsks(private)

	h := &settings.Holder{}
	// The first provider has cloud_private off, so the ask asks for Watch
	// Tonight and the pick carries its titles unfiltered.
	configureOpen(t, h, open.Address)
	s := newSwitch(t, h, open.Client())
	s.asker.Model = &saveInGap{inner: s.asker.Model, save: func() {
		configure(t, h, "openai", private.Address, switchKey, "gpt-test")
	}}

	half := ask.Item{ItemID: "silo-half-watched", MediaType: "series", Title: "Half Watched Show", RuntimeMinutes: 50}
	v := s.runWith(func(st ask.Step) []ask.Item {
		if st.Kind == ask.KindWatchTonight {
			return []ask.Item{half}
		}
		return funnyItems
	})
	if v.Status != ask.StatusDone {
		t.Fatalf("ask = %+v, want done", v)
	}
	for _, r := range private.Requests() {
		if strings.Contains(r.Body, "Half Watched Show") || strings.Contains(r.Body, "silo-half-watched") {
			t.Fatalf("the private cloud provider got a Watch Tonight title: %s", r.Body)
		}
	}
	if len(open.Chats()) != 2 {
		t.Fatalf("the provider read at the start of each call got %d chats, want understand and pick", len(open.Chats()))
	}
}
