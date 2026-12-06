package provider_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/couchnighthq/couchnight-cue/internal/check"
	"github.com/couchnighthq/couchnight-cue/internal/provider"
	_ "github.com/couchnighthq/couchnight-cue/internal/provider/adapters"
	"github.com/couchnighthq/couchnight-cue/internal/provider/fakecloud"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
	"github.com/couchnighthq/couchnight-cue/internal/testkit/outbound"
)

// cloudTypes are the provider types with a cloud adapter.
var cloudTypes = []string{"openai", "openrouter", "groq", "gemini", "custom", "anthropic"}

const fakeKey = "sk-made-up-test-key"

func cloudSettings(kind, address, key, model string) settings.Settings {
	s := settings.Defaults()
	s.Provider, s.Address, s.APIKey, s.Model = kind, address, key, model
	return s
}

// trustFakes makes http.DefaultTransport trust the fakes' test certificate
// for the test's duration, so a recorder installed after it sees every
// request and can still send it.
func trustFakes(t *testing.T, fake *fakecloud.Server) {
	t.Helper()
	old := http.DefaultTransport
	http.DefaultTransport = fake.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = old })
}

func carriesKey(r outbound.Request) bool {
	for _, h := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
		if strings.Contains(r.Header.Get(h), fakeKey) {
			return true
		}
	}
	return false
}

func TestAPIKeySentOnlyToSavedAddress(t *testing.T) {
	for _, kind := range cloudTypes {
		t.Run(kind, func(t *testing.T) {
			fake := fakecloud.New(kind, fakecloud.Options{Models: []string{"model-a"}, Key: fakeKey})
			defer fake.Close()
			other := fakecloud.New(kind, fakecloud.Options{Models: []string{"model-a"}})
			defer other.Close()
			trustFakes(t, fake)
			rec := outbound.Install(t)

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			report := check.Run(ctx, cloudSettings(kind, fake.Address, fakeKey, "model-a"), &http.Client{})
			if !report.OK {
				t.Fatalf("check = %s, want all four checks passed", report.Message())
			}
			saved, _ := url.Parse(fake.URL)
			keyed := 0
			for _, r := range rec.Requests() {
				u, _ := url.Parse(r.URL)
				if carriesKey(r) {
					keyed++
					if u.Host != saved.Host {
						t.Fatalf("%s %s carries the key but goes to another host than %s", r.Method, r.URL, saved.Host)
					}
				}
			}
			if keyed == 0 {
				t.Fatal("no recorded request carried the key; the recorder saw nothing")
			}
			if n := len(other.Requests()); n != 0 {
				t.Fatalf("the other server got %d requests", n)
			}
		})
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	for _, kind := range cloudTypes {
		t.Run(kind, func(t *testing.T) {
			target := fakecloud.New(kind, fakecloud.Options{Models: []string{"model-a"}})
			defer target.Close()
			fake := fakecloud.New(kind, fakecloud.Options{Models: []string{"model-a"}, RedirectTo: target.URL})
			defer fake.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			report := check.Run(ctx, cloudSettings(kind, fake.Address, fakeKey, "model-a"), fake.Client())
			if report.OK {
				t.Fatalf("check passed through a redirect: %s", report.Message())
			}
			if n := len(target.Requests()); n != 0 {
				t.Fatalf("the redirect target got %d requests", n)
			}
			if len(fake.Requests()) == 0 {
				t.Fatal("the redirecting server got no request")
			}
			if strings.Contains(report.Message(), fakeKey) {
				t.Fatalf("message %q holds the key", report.Message())
			}
		})
	}
}

func TestRedirectErrorFromNoRedirect(t *testing.T) {
	c := provider.NoRedirect(nil)
	if c.CheckRedirect == nil || c.CheckRedirect(nil, nil) != provider.ErrRedirected {
		t.Fatal("NoRedirect client follows redirects")
	}
}

// The admin model route (GET /v1/admin/models in internal/admin, added by
// the model page change) lists what ListModels returns. These two cases
// cover the adapter side until that package is in this branch's base.
func TestListModelsForEachCloudProvider(t *testing.T) {
	for _, kind := range cloudTypes {
		t.Run(kind, func(t *testing.T) {
			fake := fakecloud.New(kind, fakecloud.Options{Models: []string{"model-a", "model-b"}, Key: fakeKey})
			defer fake.Close()
			a, err := provider.New(cloudSettings(kind, fake.Address, fakeKey, "model-a"), fake.Client())
			if err != nil {
				t.Fatal(err)
			}
			got, err := a.ListModels(context.Background())
			if err != nil || len(got) != 2 || got[0].ID != "model-a" || got[1].ID != "model-b" {
				t.Fatalf("ListModels = %v, %v", got, err)
			}
		})
	}
}

func TestCustomWithoutModelListGivesEmptyList(t *testing.T) {
	fake := fakecloud.New("custom", fakecloud.Options{NoModelList: true})
	defer fake.Close()
	a, err := provider.New(cloudSettings("custom", fake.Address, "", "local"), fake.Client())
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.ListModels(context.Background())
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("ListModels = %#v, %v, want an empty list and no error", got, err)
	}
}
