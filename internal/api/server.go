// Package api serves one local project and its immutable preview snapshots.
package api

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tapirtests/assistant/internal/generation"
	"github.com/tapirtests/assistant/internal/provider"
	"github.com/tapirtests/assistant/internal/workspace"
)

//go:embed openapi.json
var spec []byte

type preview struct {
	base, candidate generation.Pair
	group           string
}
type session struct {
	applied                    bool
	revision, group, requestID string
	history                    []string
	proposal                   *preview
	created                    time.Time
}
type server struct {
	store    *workspace.Store
	adapter  generation.Adapter
	mu       sync.Mutex
	sessions map[string]*session
	slots    chan struct{}
}

func New(store *workspace.Store, a generation.Adapter) http.Handler {
	s := &server{store: store, adapter: a, sessions: map[string]*session{}, slots: make(chan struct{}, 2)}
	mux := http.NewServeMux()
	registerDocs(mux)
	mux.HandleFunc("GET /openapi.json", func(w http.ResponseWriter, _ *http.Request) { w.Write(spec) })
	mux.HandleFunc("GET /v1/project", s.project)
	mux.HandleFunc("POST /v1/chat", s.chat)
	mux.HandleFunc("GET /v1/proposals/{id}", s.show)
	mux.HandleFunc("POST /v1/proposals/{id}/apply", s.apply)
	mux.HandleFunc("DELETE /v1/proposals/{id}", s.reject)
	mux.HandleFunc("POST /v1/proposals/{id}/run", s.run)
	return http.NewCrossOriginProtection().Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		host := r.Host
		if h, _, e := net.SplitHostPort(host); e == nil {
			host = h
		}
		if host != "localhost" && !net.ParseIP(strings.Trim(host, "[]")).IsLoopback() {
			fail(w, 403, "loopback host required")
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || u.Host != r.Host || u.Scheme != "http" {
				fail(w, 403, "cross-origin request")
				return
			}
		}
		mux.ServeHTTP(w, r)
	}))
}
func output(w http.ResponseWriter, status int, v any) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, status int, message string) {
	output(w, status, map[string]string{"error": message})
}
func read(w http.ResponseWriter, r *http.Request, v any) bool {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt != "application/json" {
		fail(w, 415, "use application/json")
		return false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	d.UseNumber()
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		fail(w, 400, err.Error())
		return false
	}
	if _, err := d.Token(); err != io.EOF {
		fail(w, 400, "expected one JSON object")
		return false
	}
	return true
}
func pairView(p generation.Pair) any {
	return map[string]any{"revision": workspace.Revision(p), "project": json.RawMessage(p.Project), "rules": json.RawMessage(p.Rules)}
}
func (s *server) project(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.Read()
	if err != nil {
		storeError(w, err)
		return
	}
	if err = generation.Validate(p); err != nil {
		fail(w, 422, err.Error())
		return
	}
	output(w, 200, pairView(p))
}
func storeError(w http.ResponseWriter, err error) {
	if errors.Is(err, workspace.ErrConflict) {
		fail(w, 409, err.Error())
		return
	}
	fail(w, 500, err.Error())
}
func (s *server) lookup(id string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.sessions[id]
	if v != nil && time.Since(v.created) > time.Hour {
		delete(s.sessions, id)
		return nil
	}
	return v
}
func (s *server) save(v *session) string {
	id := rand.Text()
	s.mu.Lock()
	defer s.mu.Unlock()
	var oldest string
	for k, item := range s.sessions {
		if time.Since(item.created) > time.Hour {
			delete(s.sessions, k)
			continue
		}
		if oldest == "" || item.created.Before(s.sessions[oldest].created) {
			oldest = k
		}
	}
	if len(s.sessions) >= 32 {
		delete(s.sessions, oldest)
	}
	s.sessions[id] = v
	return id
}
func (s *server) acquire(w http.ResponseWriter) bool {
	select {
	case s.slots <- struct{}{}:
		return true
	default:
		fail(w, 429, "two operations are already running")
		return false
	}
}
func (s *server) chat(w http.ResponseWriter, r *http.Request) {
	var body struct {
		generation.Input
		BaseRevision   string `json:"baseRevision"`
		ConversationID string `json:"conversationId"`
	}
	if !read(w, r, &body) {
		return
	}
	if body.BaseRevision == "" || strings.TrimSpace(body.Message) == "" || len(body.Message) > 8192 {
		fail(w, 400, "baseRevision and a message of up to 8192 bytes are required")
		return
	}
	if !s.acquire(w) {
		return
	}
	defer func() { <-s.slots }()
	p, err := s.store.Read()
	if err != nil {
		storeError(w, err)
		return
	}
	rev := workspace.Revision(p)
	if rev != body.BaseRevision {
		fail(w, 409, "workspace changed; fetch current revision and regenerate")
		return
	}
	if body.ConversationID != "" {
		prev := s.lookup(body.ConversationID)
		if prev == nil {
			fail(w, 404, "unknown or expired conversation")
			return
		}
		if rev != prev.revision {
			fail(w, 409, "conversation belongs to an earlier revision")
			return
		}
		body.History = prev.history
		if body.Group == "" {
			body.Group = prev.group
		}
		if body.RequestID == "" {
			body.RequestID = prev.requestID
		}
	}
	if e := generation.Validate(p); e != nil {
		fail(w, 422, e.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	body.LoadSwagger = func() ([]byte, error) { return s.store.Swagger(p.Project) }
	ctx, usage := provider.Measure(ctx)
	calls := &countCalls{Adapter: s.adapter}
	result, err := generation.Generate(ctx, calls, p, body.Input)
	if err != nil {
		status := 422
		if errors.Is(err, generation.ErrProvider) {
			status = 502
		}
		var limited *provider.RateLimitError
		if errors.As(err, &limited) {
			status = 429
			w.Header().Set("Retry-After", fmt.Sprint(int64((limited.After+time.Second-1)/time.Second)))
		}
		if errors.Is(err, context.DeadlineExceeded) {
			status = 504
		}
		fail(w, status, err.Error())
		return
	}
	next := &session{revision: rev, created: time.Now(), group: result.Group}
	if body.RequestID == result.RequestID {
		next.requestID = body.RequestID
	}
	next.history = append([]string{}, body.History...)
	next.history = append(next.history, "User: "+body.Message)
	for _, c := range result.Cases {
		if c.Question != "" {
			next.history = append(next.history, "Assistant: "+c.Question)
		}
	}
	if len(next.history) > 16 {
		next.history = next.history[len(next.history)-16:]
	}
	response := struct {
		generation.Result
		Generation     map[string]any `json:"generation"`
		BaseRevision   string         `json:"baseRevision"`
		ConversationID string         `json:"conversationId"`
		ProposalID     string         `json:"proposalId,omitempty"`
		Diff           string         `json:"diff,omitempty"`
	}{Result: result, BaseRevision: rev, Generation: map[string]any{"instructionVersion": generation.InstructionVersion, "attempts": calls.count, "temperature": provider.Temperature, "maxTokens": provider.MaxTokens}}
	if usage.Prompt+usage.Completion > 0 {
		response.Generation["usage"] = usage
	}
	if config, ok := s.adapter.(interface{ Model() string }); ok {
		response.Generation["model"] = config.Model()
	}
	if config, ok := s.adapter.(interface{ Provider() string }); ok {
		response.Generation["provider"] = config.Provider()
	}
	if result.Candidate != nil {
		next.proposal = &preview{p, *result.Candidate, result.Group}
		response.Diff, err = workspace.Diff(p, *result.Candidate)
		if err != nil {
			fail(w, 500, err.Error())
			return
		}
	}
	id := s.save(next)
	response.ConversationID = id
	if next.proposal != nil {
		response.ProposalID = id
	}
	output(w, 200, response)
}
func (s *server) get(w http.ResponseWriter, r *http.Request) *preview {
	v := s.lookup(r.PathValue("id"))
	if v == nil || v.proposal == nil {
		fail(w, 404, "unknown or expired proposal")
		return nil
	}
	return v.proposal
}
func (s *server) show(w http.ResponseWriter, r *http.Request) {
	p := s.get(w, r)
	if p != nil {
		output(w, 200, map[string]any{"base": pairView(p.base), "candidate": pairView(p.candidate)})
	}
}
func (s *server) apply(w http.ResponseWriter, r *http.Request) {
	// Serialize discard and apply on the same proposal.
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.sessions[r.PathValue("id")]
	if v == nil || time.Since(v.created) > time.Hour || v.proposal == nil {
		fail(w, 404, "unknown or expired proposal")
		return
	}
	p := v.proposal
	if v.applied {
		current, err := s.store.Read()
		if err != nil {
			storeError(w, err)
			return
		}
		if workspace.Revision(current) != workspace.Revision(p.candidate) {
			storeError(w, workspace.ErrConflict)
			return
		}
	} else if err := s.store.Apply(p.base, p.candidate); err != nil {
		storeError(w, err)
		return
	}
	v.applied = true
	output(w, 200, map[string]string{"revision": workspace.Revision(p.candidate)})
}
func (s *server) reject(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.PathValue("id")
	if s.sessions[id] == nil || s.sessions[id].proposal == nil {
		fail(w, 404, "unknown proposal")
		return
	}
	delete(s.sessions, id)
	w.WriteHeader(204)
}
func (s *server) run(w http.ResponseWriter, r *http.Request) {
	p := s.get(w, r)
	if p == nil {
		return
	}
	var options runOptions
	if !read(w, r, &options) {
		return
	}
	var pair generation.Pair
	switch options.Version {
	case "base":
		pair = p.base
	case "candidate":
		pair = p.candidate
	default:
		fail(w, 400, "choose base or candidate")
		return
	}
	if !s.acquire(w) {
		return
	}
	defer func() { <-s.slots }()
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	report, err := trial(ctx, pair, p.group, options)
	if err != nil {
		fail(w, 422, fmt.Sprint(err))
		return
	}
	output(w, 200, report)
}

type countCalls struct {
	generation.Adapter
	count int
}

func (c *countCalls) Complete(ctx context.Context, payload []byte) ([]byte, error) {
	c.count++
	if len(payload) > 512<<10 {
		return nil, errors.New("model context exceeds 512 KiB")
	}
	return c.Adapter.Complete(ctx, payload)
}
