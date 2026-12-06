package check

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/couchnighthq/couchnight-cue/internal/provider/fakecloud"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// cloudTypes are the provider types with a cloud adapter.
var cloudTypes = []string{"openai", "openrouter", "groq", "gemini", "custom", "anthropic"}

// madeUpKey is a key no provider issued.
const madeUpKey = "sk-made-up-check-key"

func cloudRun(t *testing.T, fake *fakecloud.Server, kind, key, model string) Report {
	t.Helper()
	s := settings.Defaults()
	s.Provider, s.Address, s.APIKey, s.Model = kind, fake.Address, key, model
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return Run(ctx, s, fake.Client())
}

func TestCheckPassesForEachCloudProvider(t *testing.T) {
	for _, kind := range cloudTypes {
		t.Run(kind, func(t *testing.T) {
			fake := fakecloud.New(kind, fakecloud.Options{Models: []string{"model-a", "model-b"}, Key: madeUpKey})
			defer fake.Close()
			got := cloudRun(t, fake, kind, madeUpKey, "model-b")
			wantResults(t, got,
				Result{Name: NameAddress, Passed: true, Message: MsgPassed},
				Result{Name: NameAPIKey, Passed: true, Message: MsgPassed},
				Result{Name: NameModel, Passed: true, Message: MsgPassed},
				Result{Name: NameToolCall, Passed: true, Message: MsgPassed},
			)
		})
	}
}

func TestCheckWordsProviderErrorsWithoutProviderText(t *testing.T) {
	cases := []struct {
		status int
		want   string
	}{
		{http.StatusUnauthorized, MsgKeyRefused},
		{http.StatusPaymentRequired, MsgPayment},
		{http.StatusForbidden, MsgNoAccess},
		{http.StatusTooManyRequests, MsgRateLimited},
	}
	for _, kind := range cloudTypes {
		for _, c := range cases {
			t.Run(kind+"/"+http.StatusText(c.status), func(t *testing.T) {
				fake := fakecloud.New(kind, fakecloud.Options{Models: []string{"model-a"}, Status: c.status})
				defer fake.Close()
				got := cloudRun(t, fake, kind, madeUpKey, "model-a")
				wantResults(t, got,
					Result{Name: NameAddress, Passed: true, Message: MsgPassed},
					Result{Name: NameAPIKey, Passed: false, Message: c.want},
					Result{Name: NameModel, Passed: false, Message: MsgNotRun},
					Result{Name: NameToolCall, Passed: false, Message: MsgNotRun},
				)
				if msg := got.Message(); strings.Contains(msg, madeUpKey) || strings.Contains(msg, "refused for key") {
					t.Fatalf("message %q repeats the provider's text or the key", msg)
				}
			})
		}
	}
}

func TestCheckReportsMissingKey(t *testing.T) {
	for _, kind := range []string{"openai", "openrouter", "groq", "gemini", "anthropic"} {
		t.Run(kind, func(t *testing.T) {
			fake := fakecloud.New(kind, fakecloud.Options{Models: []string{"model-a"}})
			defer fake.Close()
			got := cloudRun(t, fake, kind, "", "model-a")
			wantResults(t, got,
				Result{Name: NameAddress, Passed: true, Message: MsgPassed},
				Result{Name: NameAPIKey, Passed: false, Message: MsgKeyMissingCloud},
				Result{Name: NameModel, Passed: false, Message: MsgNotRun},
				Result{Name: NameToolCall, Passed: false, Message: MsgNotRun},
			)
			if want := "API key: missing, this provider needs one."; !strings.Contains(got.Message(), want) {
				t.Fatalf("message %q, want it to hold %q", got.Message(), want)
			}
			// Only the address check's unkeyed probe reached the fake: no
			// model list with a key and no chat.
			reqs := fake.Requests()
			if len(reqs) != 1 || reqs[0].Method != http.MethodGet || len(fake.Chats()) != 0 {
				t.Fatalf("requests = %+v, want only the address probe", reqs)
			}
		})
	}
}

func TestCustomWithoutKeyPasses(t *testing.T) {
	fake := fakecloud.New("custom", fakecloud.Options{Models: []string{"local-model"}})
	defer fake.Close()
	got := cloudRun(t, fake, "custom", "", "local-model")
	wantResults(t, got,
		Result{Name: NameAddress, Passed: true, Message: MsgPassed},
		Result{Name: NameAPIKey, Passed: true, Message: MsgNotNeeded},
		Result{Name: NameModel, Passed: true, Message: MsgPassed},
		Result{Name: NameToolCall, Passed: true, Message: MsgPassed},
	)
	for _, r := range fake.Requests() {
		if h := r.Header.Get("Authorization"); h != "" {
			t.Fatalf("%s %s sent Authorization %q with no key set", r.Method, r.Path, h)
		}
	}
}

// Edge case beyond the plan: a redirect is refused and worded as one.
func TestCheckWordsRefusedRedirect(t *testing.T) {
	target := fakecloud.New("openai", fakecloud.Options{Models: []string{"model-a"}})
	defer target.Close()
	fake := fakecloud.New("openai", fakecloud.Options{RedirectTo: target.URL})
	defer fake.Close()
	got := cloudRun(t, fake, "openai", madeUpKey, "model-a")
	if got.Results[1].Message != MsgRedirected {
		t.Fatalf("results %+v, want the key check to say %q", got.Results, MsgRedirected)
	}
}

// Edge case beyond the plan: a cloud key is never sent over plain http.
func TestCheckRefusesKeyOverPlainHTTP(t *testing.T) {
	for _, kind := range []string{"custom", "anthropic"} {
		t.Run(kind, func(t *testing.T) {
			fake := fakecloud.New(kind, fakecloud.Options{Models: []string{"model-a"}})
			defer fake.Close()
			s := settings.Defaults()
			s.Provider, s.APIKey, s.Model = kind, madeUpKey, "model-a"
			s.Address = strings.Replace(fake.Address, "https://", "http://", 1)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			got := Run(ctx, s, fake.Client())
			if got.Results[1].Message != MsgKeyNeedsHTTPS {
				t.Fatalf("results %+v, want the key check to say %q", got.Results, MsgKeyNeedsHTTPS)
			}
		})
	}
}
