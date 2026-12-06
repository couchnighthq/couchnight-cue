// Package fakeollama is a fake Ollama server for Cue's tests. It answers the
// three Ollama calls Cue makes (/api/version, /api/tags, /api/chat) from a
// fixed list of models, and each test switches how it behaves: whether the
// models can call tools, whether it wants an API key, and how long it waits
// before answering.
package fakeollama

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"
)

// ToolMode is how the fake answers a chat request that offers tools.
type ToolMode int

const (
	// ToolsCall answers with a call to the first tool offered.
	ToolsCall ToolMode = iota
	// ToolsUnsupported answers 400 with Ollama's "does not support tools" error.
	ToolsUnsupported
	// ToolsIgnored answers with plain text and no tool call.
	ToolsIgnored
)

// Options sets how the fake behaves.
type Options struct {
	// Models are the names /api/tags lists, such as "gemma4:26b".
	Models []string
	// Tools is how /api/chat answers when offered tools.
	Tools ToolMode
	// Key, when set, makes every call require "Authorization: Bearer <Key>"
	// and answer 401 otherwise, as a key-checking proxy in front of Ollama would.
	Key string
	// EchoKey makes every error answer repeat the Authorization header it got,
	// to prove Cue never passes provider text to the owner.
	EchoKey bool
	// VersionDelay, TagsDelay and ChatDelay hold each answer back. A request
	// whose caller gives up stops waiting at once.
	VersionDelay, TagsDelay, ChatDelay time.Duration
}

// Server is a running fake. URL is its base address.
type Server struct {
	*httptest.Server
	opts Options

	mu    sync.Mutex
	auth  []string
	chats int
}

// New starts a fake with opts. Call Close when done.
func New(opts Options) *Server {
	s := &Server{opts: opts}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/version", s.version)
	mux.HandleFunc("GET /api/tags", s.tags)
	mux.HandleFunc("POST /api/chat", s.chat)
	s.Server = httptest.NewServer(mux)
	return s
}

// AuthHeaders returns the Authorization header of every request so far, in
// order; "" for a request without one.
func (s *Server) AuthHeaders() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.auth...)
}

// ChatCount returns how many /api/chat requests the fake received.
func (s *Server) ChatCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.chats
}

// begin records the request, waits out delay, and checks the key. It
// returns false when the request has been answered or abandoned.
func (s *Server) begin(w http.ResponseWriter, r *http.Request, delay time.Duration) bool {
	auth := r.Header.Get("Authorization")
	s.mu.Lock()
	s.auth = append(s.auth, auth)
	s.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return false
		}
	}
	if s.opts.Key != "" && auth != "Bearer "+s.opts.Key {
		s.fail(w, r, http.StatusUnauthorized, "unauthorized")
		return false
	}
	return true
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, status int, msg string) {
	if s.opts.EchoKey {
		msg += ": " + r.Header.Get("Authorization")
	}
	writeJSON(w, status, map[string]string{"error": msg})
}

func (s *Server) version(w http.ResponseWriter, r *http.Request) {
	if !s.begin(w, r, s.opts.VersionDelay) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"version": "0.0.0-fake"})
}

func (s *Server) tags(w http.ResponseWriter, r *http.Request) {
	if !s.begin(w, r, s.opts.TagsDelay) {
		return
	}
	type model struct {
		Name  string `json:"name"`
		Model string `json:"model"`
	}
	models := make([]model, 0, len(s.opts.Models))
	for _, m := range s.opts.Models {
		models = append(models, model{Name: m, Model: m})
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.chats++
	s.mu.Unlock()
	// Read the body before waiting: Go's server notices that the caller gave
	// up only once the request body has been read.
	var req struct {
		Model string `json:"model"`
		Tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	decodeErr := json.NewDecoder(r.Body).Decode(&req)
	if !s.begin(w, r, s.opts.ChatDelay) {
		return
	}
	if decodeErr != nil {
		s.fail(w, r, http.StatusBadRequest, "invalid JSON")
		return
	}
	if !s.has(req.Model) {
		s.fail(w, r, http.StatusNotFound, "model '"+req.Model+"' not found")
		return
	}
	message := map[string]any{"role": "assistant", "content": ""}
	switch {
	case len(req.Tools) > 0 && s.opts.Tools == ToolsUnsupported:
		s.fail(w, r, http.StatusBadRequest, "registry.ollama.ai/library/"+req.Model+" does not support tools")
		return
	case len(req.Tools) > 0 && s.opts.Tools == ToolsCall:
		message["tool_calls"] = []any{map[string]any{"function": map[string]any{
			"name":      req.Tools[0].Function.Name,
			"arguments": map[string]any{"status": "ready"},
		}}}
	default:
		message["content"] = "Ready."
	}
	writeJSON(w, http.StatusOK, map[string]any{"model": req.Model, "message": message, "done": true})
}

// has reports whether the fake lists model; an untagged name matches ":latest".
func (s *Server) has(model string) bool {
	for _, m := range s.opts.Models {
		if m == model || m == model+":latest" {
			return true
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
