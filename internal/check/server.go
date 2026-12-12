package check

import (
	"context"
	"net/http"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/couchnighthq/couchnight-cue/internal/settings"
)

// DefaultTimeout is how long Test connection may run. Silo gives the call 20
// seconds; Cue stops at 17 so its own message, not Silo's time-out, reaches
// the owner.
const DefaultTimeout = 17 * time.Second

// Server answers Silo's Test connection button (the ConfigurationChecks
// service). It checks the settings in the request, which are the owner's
// unsaved form values, and never Cue's running settings: Silo runs the test
// in a temporary copy of the plugin that has no saved state.
type Server struct {
	pluginv1.UnimplementedConfigurationChecksServer
	// Timeout bounds one check; zero means DefaultTimeout.
	Timeout time.Duration
	// Client sends the provider requests; nil means http.DefaultClient.
	Client *http.Client
}

func (s *Server) timeout() time.Duration {
	if s.Timeout <= 0 {
		return DefaultTimeout
	}
	return s.Timeout
}

// TestConfiguration runs the four checks on the staged entries. A failed
// check is ok false with Cue's message; on ok true Silo shows its own
// "Connection successful." text.
func (s *Server) TestConfiguration(ctx context.Context, req *pluginv1.TestConfigurationRequest) (*pluginv1.TestConfigurationResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout())
	defer cancel()
	report := Run(ctx, settings.Parse(req.GetConfig()), s.Client)
	return &pluginv1.TestConfigurationResponse{Ok: report.OK, Message: report.Message()}, nil
}
