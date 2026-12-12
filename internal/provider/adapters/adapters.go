// Package adapters loads every provider adapter. Each adapter registers
// itself with internal/provider from its own init function, so a package
// that calls provider.New must import this package, usually as
//
//	import _ "github.com/couchnighthq/couchnight-cue/internal/provider/adapters"
//
// A new provider adds one blank import here.
package adapters

import (
	// The Anthropic adapter registers itself as "anthropic".
	_ "github.com/couchnighthq/couchnight-cue/internal/provider/anthropic"
	// The Ollama adapter registers itself as "ollama".
	_ "github.com/couchnighthq/couchnight-cue/internal/provider/ollama"
	// The OpenAI-compatible adapter registers "openai", "openrouter",
	// "groq", "gemini" and "custom".
	_ "github.com/couchnighthq/couchnight-cue/internal/provider/openaicompat"
)
