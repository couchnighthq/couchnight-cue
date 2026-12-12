// This test package imports only provider, settings and adapters, not
// internal/check, to prove that importing adapters is enough for provider.New.
package adapters_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/couchnighthq/couchnight-cue/internal/provider"
	_ "github.com/couchnighthq/couchnight-cue/internal/provider/adapters"
	"github.com/couchnighthq/couchnight-cue/internal/provider/fakeollama"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

func TestImportRegistersOllama(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"gemma4:26b"}})
	defer fake.Close()

	s := settings.Defaults()
	s.Address = fake.URL
	a, err := provider.New(s, http.DefaultClient)
	if err != nil {
		t.Fatalf("provider.New(ollama) = %v", err)
	}
	models, err := a.ListModels(context.Background())
	if err != nil || len(models) != 1 || models[0].ID != "gemma4:26b" {
		t.Fatalf("ListModels = %v, %v", models, err)
	}
}
