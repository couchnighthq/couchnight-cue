// Package fakeollama is a fake Ollama server for Cue's tests. It answers the
// Ollama calls Cue makes (/api/version, /api/tags, /api/chat, /api/ps and
// /api/generate) from a fixed list of models, and each test switches how it
// behaves: whether the models can call tools, whether it wants an API key,
// how long it waits before answering, and whether the models start loaded
// into memory.
//
// Like Ollama, the fake loads a model into memory on its first chat or load
// request. When the caller of that request gives up before the load ends,
// the fake counts an aborted load and the model stays unloaded, which is what
// Ollama does ("client connection closed before llama-server finished
// loading, aborting load").
//
// A test can also script the answer each chat request gets (SetScript: a
// tool call, or for a request with a "format" schema the same arguments as
// the answer's JSON text), script raw answer text (SetText), read every chat
// request it received (Chats), make the server drop every chat request as if
// it were down (SetDown), and change the chat delay (SetChatDelay).
package fakeollama

import (
	"encoding/json"
	"io"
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
	// Cold makes every model start unloaded. Otherwise every model in Models
	// starts loaded, and /api/ps lists them all.
	Cold bool
	// LoadDelay is how long a chat or load request on an unloaded model waits
	// for the model to load.
	LoadDelay time.Duration
	// LoadFailures makes the first N load requests (/api/generate) answer
	// 500 without loading the model.
	LoadFailures int
}

// Server is a running fake. URL is its base address.
type Server struct {
	*httptest.Server
	opts Options

	mu        sync.Mutex
	auth      []string
	chats     int
	loads     int
	aborted   int
	failed    int
	loaded    map[string]bool
	log       []Chat
	script    func(Chat) map[string]any
	text      func(Chat) (string, bool)
	down      bool
	chatDelay *time.Duration
}

// Chat is one /api/chat request the fake received.
type Chat struct {
	// Tool is the name of the first tool offered; for a request with a
	// "format" schema and no tools, the schema's "title"; otherwise "".
	Tool string
	// Format reports whether the request sent a "format" schema.
	Format bool
	// Think is the request's "think" value, or nil when it sent none.
	Think *bool
	// Body is the raw request body, messages included.
	Body string
}

// SetScript makes each chat request that offers tools answer with a call to
// its first tool with the arguments fn returns, and each request with a
// "format" schema answer with those arguments as its JSON text. fn nil, or
// fn returning nil, answers as Options.Tools says.
func (s *Server) SetScript(fn func(Chat) map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.script = fn
}

// SetText makes each chat request for which fn returns true answer with
// fn's text and no tool call, ahead of any script: plain prose, broken JSON,
// whatever a real model might write.
func (s *Server) SetText(fn func(Chat) (string, bool)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.text = fn
}

// SetDown makes every chat request fail as if nothing answered: the fake
// closes the connection without a reply.
func (s *Server) SetDown(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down = down
}

// SetChatDelay replaces Options.ChatDelay.
func (s *Server) SetChatDelay(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chatDelay = &d
}

// Chats returns every chat request so far, in order.
func (s *Server) Chats() []Chat {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Chat(nil), s.log...)
}

// New starts a fake with opts. Call Close when done.
func New(opts Options) *Server {
	s := &Server{opts: opts, loaded: map[string]bool{}}
	if !opts.Cold {
		for _, m := range opts.Models {
			s.loaded[m] = true
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/version", s.version)
	mux.HandleFunc("GET /api/tags", s.tags)
	mux.HandleFunc("POST /api/chat", s.chat)
	mux.HandleFunc("GET /api/ps", s.ps)
	mux.HandleFunc("POST /api/generate", s.generate)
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

// Loads returns how many load requests (/api/generate) the fake received.
func (s *Server) Loads() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loads
}

// AbortedLoads returns how many loads stopped because their caller gave up
// before the model finished loading.
func (s *Server) AbortedLoads() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.aborted
}

// IsLoaded reports whether model is loaded into memory now.
func (s *Server) IsLoaded(model string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loaded[s.name(model)]
}

// Unload removes model from memory, as Ollama does when its keep-alive
// time runs out.
func (s *Server) Unload(model string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.loaded, s.name(model))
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
	// Read the body before waiting: Go's server notices that the caller gave
	// up only once the request body has been read.
	raw, readErr := io.ReadAll(r.Body)
	var req struct {
		Model string `json:"model"`
		Tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
		Format json.RawMessage `json:"format"`
		Think  *bool           `json:"think"`
	}
	decodeErr := json.Unmarshal(raw, &req)
	if readErr != nil {
		decodeErr = readErr
	}
	c := Chat{Body: string(raw), Think: req.Think}
	if len(req.Format) > 0 && string(req.Format) != "null" {
		c.Format = true
		var schema struct {
			Title string `json:"title"`
		}
		_ = json.Unmarshal(req.Format, &schema)
		c.Tool = schema.Title
	}
	if len(req.Tools) > 0 {
		c.Tool = req.Tools[0].Function.Name
	}
	s.mu.Lock()
	s.chats++
	s.log = append(s.log, c)
	down, script, text, delay := s.down, s.script, s.text, s.opts.ChatDelay
	if s.chatDelay != nil {
		delay = *s.chatDelay
	}
	s.mu.Unlock()
	if down {
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
				return
			}
		}
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	if !s.begin(w, r, delay) {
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
	if !s.load(r, req.Model) {
		return
	}
	message := map[string]any{"role": "assistant", "content": ""}
	if text != nil {
		if t, ok := text(c); ok {
			message["content"] = t
			writeJSON(w, http.StatusOK, map[string]any{"model": req.Model, "message": message, "done": true})
			return
		}
	}
	var scripted map[string]any
	if script != nil && ((len(req.Tools) > 0 && s.opts.Tools != ToolsUnsupported) || (c.Format && len(req.Tools) == 0)) {
		scripted = script(c)
	}
	switch {
	case scripted != nil && len(req.Tools) == 0:
		answer, _ := json.Marshal(scripted)
		message["content"] = string(answer)
	case scripted != nil:
		message["tool_calls"] = []any{map[string]any{"function": map[string]any{
			"name": c.Tool, "arguments": scripted,
		}}}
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

// ps lists the loaded models, as Ollama's /api/ps does.
func (s *Server) ps(w http.ResponseWriter, r *http.Request) {
	if !s.begin(w, r, 0) {
		return
	}
	type model struct {
		Name  string `json:"name"`
		Model string `json:"model"`
	}
	models := []model{}
	s.mu.Lock()
	for _, m := range s.opts.Models {
		if s.loaded[m] {
			models = append(models, model{Name: m, Model: m})
		}
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

// generate answers a load request: a generate call with no prompt, which
// Ollama answers once the model is in memory.
func (s *Server) generate(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.loads++
	s.mu.Unlock()
	var req struct {
		Model string `json:"model"`
	}
	decodeErr := json.NewDecoder(r.Body).Decode(&req)
	if !s.begin(w, r, 0) {
		return
	}
	s.mu.Lock()
	fail := s.failed < s.opts.LoadFailures
	if fail {
		s.failed++
	}
	s.mu.Unlock()
	switch {
	case decodeErr != nil:
		s.fail(w, r, http.StatusBadRequest, "invalid JSON")
		return
	case !s.has(req.Model):
		s.fail(w, r, http.StatusNotFound, "model '"+req.Model+"' not found")
		return
	case fail:
		s.fail(w, r, http.StatusInternalServerError, "llama runner process has terminated")
		return
	}
	if !s.load(r, req.Model) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"model": req.Model, "response": "", "done": true, "done_reason": "load"})
}

// load waits LoadDelay for an unloaded model and marks it loaded. When the
// caller gives up first it counts an aborted load, leaves the model unloaded
// and returns false.
func (s *Server) load(r *http.Request, model string) bool {
	name := s.name(model)
	s.mu.Lock()
	ready := s.loaded[name]
	s.mu.Unlock()
	if ready {
		return true
	}
	if s.opts.LoadDelay > 0 {
		select {
		case <-time.After(s.opts.LoadDelay):
		case <-r.Context().Done():
			s.mu.Lock()
			s.aborted++
			s.mu.Unlock()
			return false
		}
	}
	s.mu.Lock()
	s.loaded[name] = true
	s.mu.Unlock()
	return true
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

// name returns the listed name model refers to: itself, or model+":latest"
// for an untagged name that only matches that.
func (s *Server) name(model string) string {
	for _, m := range s.opts.Models {
		if m == model {
			return m
		}
	}
	for _, m := range s.opts.Models {
		if m == model+":latest" {
			return m
		}
	}
	return model
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
