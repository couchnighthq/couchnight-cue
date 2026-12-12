// Package fakecloud is a fake cloud model provider for Cue's tests. One
// Server plays one provider type:
//
//   - "openai", "custom", "openrouter", "groq": an OpenAI-compatible service,
//     GET <prefix>/models and POST <prefix>/chat/completions, under the path
//     prefix that type's usual address leads to (for example /openai/v1 for
//     Groq, whose address is https://api.groq.com/openai).
//   - "gemini": Gemini's own model list, GET /v1beta/models, and its
//     OpenAI-compatible chat, POST /v1beta/openai/chat/completions.
//   - "anthropic": Anthropic's GET /v1/models and POST /v1/messages.
//
// The server speaks https with Go's test certificate, because Cue sends a
// cloud API key only over https; Client returns an HTTP client that trusts
// it. Each test switches how it behaves (Options), scripts the tool call each
// chat answers with (SetScript) and reads every request it got (Requests).
// The keys in tests are made up; no real key is ever used.
package fakecloud

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"
)

// ToolMode is how the fake answers a chat that offers tools.
type ToolMode int

const (
	// ToolsCall answers with a call to the first tool offered.
	ToolsCall ToolMode = iota
	// ToolsIgnored answers with plain text and no tool call.
	ToolsIgnored
)

// Options sets how the fake behaves.
type Options struct {
	// Models are the model ids the model list answers with. For "gemini"
	// each is listed as "models/<id>" with generateContent support.
	Models []string
	// GeminiNonChat are more Gemini models listed without generateContent
	// support, such as embedding models.
	GeminiNonChat []string
	// Key, when set, makes every request need that key ("Authorization:
	// Bearer <Key>", "x-api-key" or "x-goog-api-key") and answer 401 otherwise.
	Key string
	// Status, when set, makes every request that carries a key answer that
	// status, with an error body that repeats the key, to prove Cue never
	// passes provider text on.
	Status int
	// NoModelList makes the model list answer 404, as a service that lists
	// no models does.
	NoModelList bool
	// RedirectTo, when set, makes every request answer 307 to the same path
	// on RedirectTo.
	RedirectTo string
	// Tools is how a chat answers when offered tools.
	Tools ToolMode
	// ChatDelay holds each chat answer back. A caller that gives up stops
	// the wait at once.
	ChatDelay time.Duration
}

// Request is one request the fake received.
type Request struct {
	Method string
	Path   string
	Header http.Header
	// Body is the raw request body.
	Body string
	// Tool is the name of the first tool a chat offered, or "".
	Tool string
}

// Server is a running fake. Address is the address an owner would type for
// its provider type, such as URL + "/openai" for Groq.
type Server struct {
	*httptest.Server
	Address string

	kind   string
	prefix string
	opts   Options

	mu     sync.Mutex
	log    []Request
	script func(Request) map[string]any
}

// New starts a fake for provider type kind ("openai", "custom",
// "openrouter", "groq", "gemini" or "anthropic").
func New(kind string, opts Options) *Server {
	s := &Server{kind: kind, opts: opts}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(s.handle))
	switch kind {
	case "openrouter":
		s.Address, s.prefix = s.URL+"/api/v1", "/api/v1"
	case "groq":
		s.Address, s.prefix = s.URL+"/openai", "/openai/v1"
	case "gemini":
		s.Address, s.prefix = s.URL, "/v1beta/openai"
	case "anthropic":
		s.Address, s.prefix = s.URL, "/v1"
	default:
		s.Address, s.prefix = s.URL, "/v1"
	}
	return s
}

// Client returns an HTTP client that trusts the fake's certificate. Every
// fakecloud server uses Go's one test certificate, so it trusts them all.
func (s *Server) Client() *http.Client { return s.Server.Client() }

// SetScript makes each chat that offers tools answer with a call to its
// first tool with the arguments fn returns. fn nil, or fn returning nil,
// answers as Options.Tools says.
func (s *Server) SetScript(fn func(Request) map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.script = fn
}

// Requests returns every request received so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.log...)
}

// Chats returns every chat request received so far.
func (s *Server) Chats() []Request {
	var out []Request
	for _, r := range s.Requests() {
		if r.Method == http.MethodPost {
			out = append(out, r)
		}
	}
	return out
}

// key returns the key a request carries in any of the three headers.
func key(r *http.Request) string {
	if v, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return v
	}
	if v := r.Header.Get("X-Api-Key"); v != "" {
		return v
	}
	return r.Header.Get("X-Goog-Api-Key")
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	req := Request{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Body: string(body)}
	var chat struct {
		Model string `json:"model"`
		Tools []struct {
			Name     string `json:"name"`
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	_ = json.Unmarshal(body, &chat)
	if len(chat.Tools) > 0 {
		req.Tool = chat.Tools[0].Function.Name
		if req.Tool == "" {
			req.Tool = chat.Tools[0].Name
		}
	}
	s.mu.Lock()
	s.log = append(s.log, req)
	script := s.script
	s.mu.Unlock()

	if s.opts.RedirectTo != "" {
		http.Redirect(w, r, s.opts.RedirectTo+r.URL.Path, http.StatusTemporaryRedirect)
		return
	}
	got := key(r)
	if s.opts.Status != 0 && got != "" {
		writeJSON(w, s.opts.Status, map[string]any{"error": map[string]any{
			"message": "request refused for key " + got, "type": "error",
		}})
		return
	}
	if s.opts.Key != "" && got != s.opts.Key {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{
			"message": "invalid key " + got, "type": "authentication_error",
		}})
		return
	}

	switch {
	case r.Method == http.MethodGet && s.kind == "gemini" && r.URL.Path == "/v1beta/models":
		s.geminiModels(w)
	case r.Method == http.MethodGet && r.URL.Path == s.prefix+"/models":
		s.models(w)
	case r.Method == http.MethodPost && s.kind == "anthropic" && r.URL.Path == "/v1/messages":
		s.chat(w, r, req, chat.Model, script, anthropicAnswer)
	case r.Method == http.MethodPost && s.kind != "anthropic" && r.URL.Path == s.prefix+"/chat/completions":
		s.chat(w, r, req, chat.Model, script, openAIAnswer)
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{"message": "not found"}})
	}
}

func (s *Server) models(w http.ResponseWriter) {
	if s.opts.NoModelList {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{"message": "not found"}})
		return
	}
	data := []map[string]any{}
	for _, m := range s.opts.Models {
		if s.kind == "anthropic" {
			data = append(data, map[string]any{"id": m, "type": "model", "display_name": m, "created_at": "2026-01-01T00:00:00Z"})
		} else {
			data = append(data, map[string]any{"id": m, "object": "model", "created": 0, "owned_by": "fake"})
		}
	}
	if s.kind == "anthropic" {
		writeJSON(w, http.StatusOK, map[string]any{"data": data, "has_more": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func (s *Server) geminiModels(w http.ResponseWriter) {
	list := []map[string]any{}
	for _, m := range s.opts.Models {
		list = append(list, map[string]any{"name": "models/" + m, "supportedGenerationMethods": []string{"generateContent", "countTokens"}})
	}
	for _, m := range s.opts.GeminiNonChat {
		list = append(list, map[string]any{"name": "models/" + m, "supportedGenerationMethods": []string{"embedContent"}})
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": list})
}

func (s *Server) known(model string) bool {
	for _, m := range s.opts.Models {
		if m == model {
			return true
		}
	}
	return false
}

// answer builds a chat answer body: a call to tool with args, or text when
// tool is "".
type answer func(model, tool string, args map[string]any) map[string]any

func (s *Server) chat(w http.ResponseWriter, r *http.Request, req Request, model string, script func(Request) map[string]any, build answer) {
	if s.opts.ChatDelay > 0 {
		select {
		case <-time.After(s.opts.ChatDelay):
		case <-r.Context().Done():
			return
		}
	}
	if !s.known(model) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{"message": "model not found"}})
		return
	}
	var args map[string]any
	if script != nil && req.Tool != "" {
		args = script(req)
	}
	switch {
	case args != nil:
		writeJSON(w, http.StatusOK, build(model, req.Tool, args))
	case req.Tool != "" && s.opts.Tools == ToolsCall:
		writeJSON(w, http.StatusOK, build(model, req.Tool, map[string]any{"status": "ready"}))
	default:
		writeJSON(w, http.StatusOK, build(model, "", nil))
	}
}

func openAIAnswer(model, tool string, args map[string]any) map[string]any {
	msg := map[string]any{"role": "assistant", "content": "Here you go."}
	finish := "stop"
	if tool != "" {
		raw, _ := json.Marshal(args)
		msg["content"] = nil
		msg["tool_calls"] = []map[string]any{{
			"id": "call_1", "type": "function",
			"function": map[string]any{"name": tool, "arguments": string(raw)},
		}}
		finish = "tool_calls"
	}
	return map[string]any{
		"id": "chatcmpl-1", "object": "chat.completion", "created": 0, "model": model,
		"choices": []map[string]any{{"index": 0, "finish_reason": finish, "message": msg}},
	}
}

func anthropicAnswer(model, tool string, args map[string]any) map[string]any {
	content := []map[string]any{{"type": "text", "text": "Here you go."}}
	stop := "end_turn"
	if tool != "" {
		content = []map[string]any{{"type": "tool_use", "id": "toolu_1", "name": tool, "input": args}}
		stop = "tool_use"
	}
	return map[string]any{
		"id": "msg_1", "type": "message", "role": "assistant", "model": model,
		"content": content, "stop_reason": stop,
		"usage": map[string]any{"input_tokens": 1, "output_tokens": 1},
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		panic(fmt.Sprintf("fakecloud: encode answer: %v", err))
	}
}
