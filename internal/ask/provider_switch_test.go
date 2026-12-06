package ask_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/couchnighthq/couchnight-cue/internal/ask"
	"github.com/couchnighthq/couchnight-cue/internal/modelclient"
	"github.com/couchnighthq/couchnight-cue/internal/provider/fakecloud"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

const switchKey = "sk-made-up-switch-key"

// configure saves provider settings in h as Silo would after the owner
// presses Save.
func configure(t *testing.T, h *settings.Holder, kind, address, key, model string) {
	t.Helper()
	main, err := structpb.NewStruct(map[string]any{"provider": kind, "address": address, "api_key": key, "cloud_private": true})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := structpb.NewStruct(map[string]any{"model": model})
	_ = h.Configure(context.Background(), []*pluginv1.ConfigEntry{
		{Key: settings.EntryKey, Value: main}, {Key: settings.ModelEntryKey, Value: m},
	})
}

// configureOpen saves a "custom" provider at address with cloud_private off.
func configureOpen(t *testing.T, h *settings.Holder, address string) {
	t.Helper()
	main, err := structpb.NewStruct(map[string]any{"provider": "custom", "address": address, "cloud_private": false})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := structpb.NewStruct(map[string]any{"model": "local-model"})
	_ = h.Configure(context.Background(), []*pluginv1.ConfigEntry{
		{Key: settings.EntryKey, Value: main}, {Key: settings.ModelEntryKey, Value: m},
	})
}

// scriptAsks makes fake read every ask as "funny" and pick candidate c1.
func scriptAsks(fake *fakecloud.Server) {
	fake.SetScript(func(r fakecloud.Request) map[string]any {
		if r.Tool == modelclient.ToolUnderstand {
			return map[string]any{"query": "funny"}
		}
		return map[string]any{"picks": []any{map[string]any{"item_id": "c1", "reason": "Funny."}}, "reply": "Here you go."}
	})
}

type switchHarness struct {
	t     *testing.T
	asker *ask.Asker
	o     ask.Owner
}

func newSwitch(t *testing.T, h *settings.Holder, client *http.Client) *switchHarness {
	return &switchHarness{t: t, o: ask.Owner{UserID: 1, ProfileID: "p1"}, asker: &ask.Asker{
		Jobs: ask.NewStore(time.Now), Settings: h, Model: modelclient.New(h, client), ModelTimeout: 3 * time.Second,
	}}
}

// run sends "something funny" through to the end, answering every step
// with items.
func (s *switchHarness) run(items []ask.Item) ask.View {
	s.t.Helper()
	return s.runWith(func(ask.Step) []ask.Item { return items })
}

// runWith sends "something funny" through to the end, answering each step
// with what answer returns for it.
func (s *switchHarness) runWith(answer func(ask.Step) []ask.Item) ask.View {
	s.t.Helper()
	job, err := s.asker.Start(context.Background(), s.o, "something funny", "")
	if err != nil {
		s.t.Fatal(err)
	}
	for range 4 {
		s.asker.Wait()
		v, err := s.asker.Jobs.Get(s.o, job.ID)
		if err != nil {
			s.t.Fatal(err)
		}
		if v.Status != ask.StatusNeedsSteps {
			return v
		}
		var rs []ask.Result
		for _, st := range v.Steps {
			rs = append(rs, ask.Result{StepID: st.StepID, OK: true, Items: answer(st)})
		}
		if err := s.asker.SubmitResults(s.o, job.ID, v.Round, rs); err != nil {
			s.t.Fatal(err)
		}
	}
	s.t.Fatal("the ask did not end")
	return ask.View{}
}

var funnyItems = []ask.Item{
	{ItemID: "i1", MediaType: "movie", Title: "Hot Fuzz", RuntimeMinutes: 121, Genres: []string{"Comedy"}},
	{ItemID: "i2", MediaType: "movie", Title: "Paddington", RuntimeMinutes: 95, Genres: []string{"Family"}},
}

func TestNextAskUsesChangedProvider(t *testing.T) {
	first := fakecloud.New("openai", fakecloud.Options{Models: []string{"gpt-test"}, Key: switchKey})
	defer first.Close()
	second := fakecloud.New("anthropic", fakecloud.Options{Models: []string{"claude-test"}, Key: switchKey})
	defer second.Close()
	scriptAsks(first)
	scriptAsks(second)

	h := &settings.Holder{}
	configure(t, h, "openai", first.Address, switchKey, "gpt-test")
	s := newSwitch(t, h, first.Client())

	if v := s.run(funnyItems); v.Status != ask.StatusDone || v.Reply != "Here you go." {
		t.Fatalf("first ask = %+v, want the model's answer", v)
	}
	if n := len(first.Chats()); n != 2 {
		t.Fatalf("the first provider got %d chats, want understand and pick", n)
	}

	// The owner switches to Anthropic and saves; Silo sends the new settings.
	configure(t, h, "anthropic", second.Address, switchKey, "claude-test")
	if v := s.run(funnyItems); v.Status != ask.StatusDone || v.Reply != "Here you go." {
		t.Fatalf("second ask = %+v, want the model's answer", v)
	}
	if n := len(second.Chats()); n != 2 {
		t.Fatalf("the new provider got %d chats, want understand and pick", n)
	}
	if n := len(first.Chats()); n != 2 {
		t.Fatalf("the old provider got %d chats after the switch, want still 2", n)
	}
}

func TestProviderFailureFallsBackToWordSearch(t *testing.T) {
	cases := map[string]struct {
		opts fakecloud.Options
		key  string
	}{
		"rate limited": {fakecloud.Options{Models: []string{"gpt-test"}, Status: http.StatusTooManyRequests}, switchKey},
		"missing key":  {fakecloud.Options{Models: []string{"gpt-test"}}, ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			fake := fakecloud.New("openai", c.opts)
			defer fake.Close()
			scriptAsks(fake)
			h := &settings.Holder{}
			configure(t, h, "openai", fake.Address, c.key, "gpt-test")
			v := newSwitch(t, h, fake.Client()).run(funnyItems)
			if v.Status != ask.StatusDone || len(v.Cards) == 0 {
				t.Fatalf("ask = %+v, want word-search cards", v)
			}
			for _, card := range v.Cards {
				if card.Reason != ask.ReasonWords {
					t.Fatalf("card %+v, want the word-search reason", card)
				}
			}
			if c.key == "" && len(fake.Requests()) != 0 {
				t.Fatalf("with no key the provider got %d requests, want none", len(fake.Requests()))
			}
		})
	}
}
