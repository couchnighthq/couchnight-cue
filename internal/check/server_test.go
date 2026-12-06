package check

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/couchnighthq/couchnight-cue/internal/provider/fakeollama"
	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

func configEntry(t *testing.T, key string, value map[string]any) *pluginv1.ConfigEntry {
	t.Helper()
	s, err := structpb.NewStruct(value)
	if err != nil {
		t.Fatal(err)
	}
	return &pluginv1.ConfigEntry{Key: key, Value: s}
}

func TestServerUsesStagedConfig(t *testing.T) {
	fake := fakeollama.New(fakeollama.Options{Models: []string{"qwen3:32b"}})
	defer fake.Close()

	// The server has no holder: it can only check what the request carries.
	srv := &Server{Client: http.DefaultClient}
	if srv.timeout() != DefaultTimeout || DefaultTimeout != 17*time.Second {
		t.Fatalf("zero Timeout uses %v, DefaultTimeout = %v, want 17s", srv.timeout(), DefaultTimeout)
	}

	staged := []*pluginv1.ConfigEntry{
		configEntry(t, settings.EntryKey, map[string]any{"address": fake.URL}),
		configEntry(t, settings.ModelEntryKey, map[string]any{"model": "qwen3:32b"}),
	}
	resp, err := srv.TestConfiguration(context.Background(), &pluginv1.TestConfigurationRequest{Config: staged})
	if err != nil {
		t.Fatalf("TestConfiguration error %v", err)
	}
	if !resp.GetOk() {
		t.Fatalf("staged config failed: %q", resp.GetMessage())
	}

	// The same address with the default model, which the fake lacks, fails.
	staged = staged[:1]
	resp, err = srv.TestConfiguration(context.Background(), &pluginv1.TestConfigurationRequest{Config: staged})
	if err != nil {
		t.Fatalf("TestConfiguration error %v", err)
	}
	if resp.GetOk() || !strings.Contains(resp.GetMessage(), "model gemma4:26b not found") {
		t.Fatalf("default model: ok=%v message=%q", resp.GetOk(), resp.GetMessage())
	}

	// The server's Timeout bounds the whole check.
	slow := fakeollama.New(fakeollama.Options{Models: []string{"qwen3:32b"}, ChatDelay: 10 * time.Second})
	defer slow.Close()
	srv.Timeout = 200 * time.Millisecond
	start := time.Now()
	resp, err = srv.TestConfiguration(context.Background(), &pluginv1.TestConfigurationRequest{Config: []*pluginv1.ConfigEntry{
		configEntry(t, settings.EntryKey, map[string]any{"address": slow.URL}),
		configEntry(t, settings.ModelEntryKey, map[string]any{"model": "qwen3:32b"}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > time.Second || resp.GetOk() || !strings.Contains(resp.GetMessage(), "model is loading, try again") {
		t.Fatalf("slow model after %v: ok=%v message=%q", time.Since(start), resp.GetOk(), resp.GetMessage())
	}
}
