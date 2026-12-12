// Package cuelog is Cue's log. Cue writes one JSON object per line to
// stderr, in the shape hclog writes: "@level", "@message", "@timestamp",
// "@module", then the fields. Silo starts Cue through go-plugin, which copies
// the plugin's stderr into Silo's own log, and a host that gives go-plugin a
// logger shows each line at its level with its fields.
//
// Cue never logs what a person typed, titles, or profile and user ids: a
// line may carry an ask id, a step or model call kind, an error code, a
// duration and an error, and nothing more personal than that.
package cuelog

import (
	"io"
	"log/slog"
	"strings"
)

// Module is the "@module" every line carries.
const Module = "couchnight-cue"

// New returns a logger that writes hclog-style JSON lines to w, at Info and
// above.
func New(w io.Writer) *slog.Logger {
	h := slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level: slog.LevelInfo,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) > 0 {
				return a
			}
			switch a.Key {
			case slog.TimeKey:
				a.Key = "@timestamp"
			case slog.LevelKey:
				a.Key = "@level"
				if l, ok := a.Value.Any().(slog.Level); ok {
					a.Value = slog.StringValue(strings.ToLower(l.String()))
				}
			case slog.MessageKey:
				a.Key = "@message"
			}
			return a
		},
	})
	return slog.New(h).With("@module", Module)
}

// Or returns l, or a logger that drops everything when l is nil.
func Or(l *slog.Logger) *slog.Logger {
	if l != nil {
		return l
	}
	return slog.New(slog.DiscardHandler)
}
