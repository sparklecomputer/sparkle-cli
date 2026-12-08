package apitest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Key is the API key a Server takes.
const Key = "spk_test_mock"

// Server plays the API. It finds a moment in any turn with a telling word, at once, and a custom
// moment fires on the word budget.
type Server struct {
	// DropStream cuts each stream's first connection in the middle of its second event.
	DropStream bool
	// ResetStream makes the organization's stream say it lost events when a connection resumes.
	ResetStream bool
	// RefuseListeners answers that many requests for the organization's stream with a 429 first.
	RefuseListeners int
	// RefuseEvaluations answers that many evaluations with a 429 first.
	RefuseEvaluations int
	// Log gets a line per request, when set.
	Log func(string)

	spec    *Spec
	mux     *http.ServeMux
	mu      sync.Mutex
	changed *sync.Cond
	ids     int
	convs   map[string]*conversation
	events  feed
	// Requests lists what was asked as "METHOD /path", and Broken how any broke the spec.
	requests, broken []string
}

type conversation struct {
	title   string
	turns   []turn
	moments int
	ended   bool
	events  feed
}

// feed is what a stream has sent so far, each event as the stream writes it.
type feed struct {
	frames      []string
	connections int
}

func (f *feed) add(event object) {
	b, _ := json.Marshal(event)
	f.frames = append(f.frames, fmt.Sprintf("id: %d-0\nevent: %s\ndata: %s\n\n", len(f.frames)+1, event["type"], b))
}

type turn struct {
	ID      string  `json:"id"`
	Speaker string  `json:"speaker"`
	Name    *string `json:"name"`
	End     float64 `json:"end"`
	Text    string  `json:"text"`
}

// NewServer returns a Server to mount at /public/v1.
func NewServer() (*Server, error) {
	spec, err := LoadSpec()
	if err != nil {
		return nil, err
	}
	s := &Server{spec: spec, mux: http.NewServeMux(), convs: map[string]*conversation{}}
	s.changed = sync.NewCond(&s.mu)
	s.mux.HandleFunc("GET /me", s.me)
	s.mux.HandleFunc("POST /conversations", s.create)
	s.mux.HandleFunc("POST /conversations/import", s.importCall)
	s.mux.HandleFunc("POST /conversations/{id}/turns", s.addTurns)
	s.mux.HandleFunc("POST /conversations/{id}/end", s.end)
	s.mux.HandleFunc("GET /conversations/{id}/stream", s.conversationStream)
	s.mux.HandleFunc("GET /events/stream", s.eventStream)
	s.mux.HandleFunc("POST /conversations/{id}/audio-sessions", s.audioSession)
	s.mux.HandleFunc("POST /moments/evaluate", s.evaluate)
	return s, nil
}

// Requests lists the requests so far as "METHOD /path".
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

// Broken lists how requests broke the spec.
func (s *Server) Broken() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.broken...)
}

// Live counts the conversations still live.
func (s *Server) Live() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.convs {
		if !c.ended {
			n++
		}
	}
	return n
}

// Texts lists what was said in every conversation, in the order it arrived.
func (s *Server) Texts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var texts []string
	for _, c := range s.convs {
		for _, t := range c.turns {
			texts = append(texts, t.Text)
		}
	}
	return texts
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/public/v1")
	if strings.HasSuffix(path, "/audio") {
		s.audioSocket(w, r)
		return
	}
	body, _ := io.ReadAll(r.Body)
	err := s.spec.CheckRequest(r, path, body)
	s.mu.Lock()
	s.requests = append(s.requests, r.Method+" "+path)
	if err != nil {
		s.broken = append(s.broken, err.Error())
	}
	s.mu.Unlock()
	if s.Log != nil {
		s.Log(fmt.Sprintf("%s %s Last-Event-ID=%q %v", r.Method, path, r.Header.Get("Last-Event-ID"), err))
	}
	switch {
	case r.Header.Get("X-API-Key") != Key:
		refuse(w, 401, "unauthorized.api_key", "The API key is invalid.")
	case err != nil:
		refuse(w, 400, "validation.spec", err.Error())
	default:
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.URL.Path = path
		s.mux.ServeHTTP(w, r)
	}
}

func refuse(w http.ResponseWriter, status int, code, detail string) {
	answer(w, status, object{
		"type": "about:blank", "title": http.StatusText(status), "status": status, "code": code, "detail": detail,
		"request_id": "req_mock", "timestamp": "2026-12-03T15:00:00Z",
	})
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) me(w http.ResponseWriter, _ *http.Request) {
	answer(w, 200, object{
		"type": "api_key", "principal_id": "key_mock", "tenant_id": "ten_mock", "organization_id": "org_mock", "role": "editor",
	})
}

func (s *Server) add(title string) string {
	s.ids++
	id := fmt.Sprintf("cnv_%d", s.ids)
	c := &conversation{title: title}
	s.convs[id] = c
	// Only webhooks and the organization's stream hear of a new conversation.
	s.events.add(s.event("conversation.created", c.resource(id)))
	s.changed.Broadcast()
	return id
}

func (c *conversation) resource(id string) object {
	status := "live"
	if c.ended {
		status = "ended"
	}
	const at = "2026-12-03T15:00:00Z"
	return object{
		"id": id, "tenant_id": "ten_mock", "organization_id": "org_mock", "environment": "test", "origin": "api",
		"status": status, "title": c.title, "metadata": object{}, "moment_types": []string{}, "moments_count": c.moments,
		"usage": object{"metered_seconds": 0, "transcription_seconds": 0}, "started_at": at, "created_at": at, "updated_at": at,
	}
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	var in struct{ Title string }
	_ = json.NewDecoder(r.Body).Decode(&in)
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.add(in.Title)
	answer(w, 201, object{"conversation": s.convs[id].resource(id), "receivers": []any{}})
}

func (s *Server) importCall(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title string
		Turns []turn
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.add(in.Title)
	s.say(id, in.Turns)
	s.finish(id, "completed")
	answer(w, 202, object{"conversation": s.convs[id].resource(id)})
}

func (s *Server) addTurns(w http.ResponseWriter, r *http.Request) {
	var in struct{ Turns []turn }
	_ = json.NewDecoder(r.Body).Decode(&in)
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.PathValue("id")
	if c := s.convs[id]; c == nil || c.ended {
		refuse(w, 409, "conflict.conversation_ended", "The conversation has ended.")
		return
	}
	s.say(id, in.Turns)
	w.WriteHeader(202)
}

func (s *Server) end(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.PathValue("id")
	if !s.convs[id].ended {
		s.finish(id, "requested")
	}
	answer(w, 200, s.convs[id].resource(id))
}

var tells = []struct{ word, kind string }{
	{"not sure", "knowledge_gap"}, {"let's go with", "decision"}, {"i'll", "request.do"}, {"pull up", "request.find"},
}

func (s *Server) say(id string, turns []turn) {
	c := s.convs[id]
	for _, t := range turns {
		c.turns = append(c.turns, t)
		for _, tell := range tells {
			if strings.Contains(strings.ToLower(t.Text), tell.word) {
				c.moments++
				s.emit(c, "moment.detected", object{
					"id": fmt.Sprintf("mom_%s_%d", id, c.moments), "object": "moment", "conversation_id": id, "kind": tell.kind,
					"title": nil, "text": t.Text, "speaker": object{"key": t.Speaker, "name": t.Name}, "at": t.End,
					"confidence": 0.9, "turn_ids": []string{t.ID}, "settled_ms": 0, "classifier": "mock", "definition": nil,
					"created_at": "2026-12-03T15:00:00Z",
				})
				break
			}
		}
	}
}

func (s *Server) finish(id, reason string) {
	c := s.convs[id]
	c.ended = true
	s.emit(c, "conversation.ended", object{
		"conversation": c.resource(id), "reason": reason, "summary": object{
			"moments_count": c.moments, "moments_by_kind": object{}, "duration_s": 1.5, "turns_count": len(c.turns),
		},
	})
}

func (s *Server) event(eventType string, data object) object {
	s.ids++
	return object{
		"id": fmt.Sprintf("evt_%d", s.ids), "object": "event", "type": eventType, "livemode": false,
		"created_at": "2026-12-03T15:00:00Z", "data": data,
	}
}

func (s *Server) emit(c *conversation, eventType string, data object) {
	event := s.event(eventType, data)
	c.events.add(event)
	if eventType == "moment.detected" {
		// Only webhooks and the organization's stream say which call a moment is from.
		data["conversation"] = object{
			"title": c.title, "metadata": object{}, "url": fmt.Sprintf("https://app.sparkle.ai/conversations/%s", data["conversation_id"]),
		}
	}
	s.events.add(event)
	s.changed.Broadcast()
}

func (s *Server) conversationStream(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	c := s.convs[r.PathValue("id")]
	s.mu.Unlock()
	if c == nil {
		refuse(w, 404, "not_found.conversation", "Conversation not found.")
		return
	}
	s.stream(w, r, &c.events, 0, "")
}

// eventStream starts with its position, for a client to resume from before it has had an event.
func (s *Server) eventStream(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	head := len(s.events.frames)
	refused := s.RefuseListeners > 0
	if refused {
		s.RefuseListeners--
	}
	s.mu.Unlock()
	if refused {
		refuse(w, 429, "rate_limit.event_streams", "the organization already has 25 test event streams open")
		return
	}
	if r.Header.Get("Last-Event-ID") == "" {
		s.stream(w, r, &s.events, head, fmt.Sprintf("id: %d-0\n\n", head))
		return
	}
	reset := ""
	if s.ResetStream {
		reset = "event: stream.reset\ndata: {\"type\":\"stream.reset\"}\n\n"
	}
	s.stream(w, r, &s.events, 0, reset)
}

// stream sends a feed from next on, or from after the event the client names. It stays open after a
// conversation has ended, as the API's streams do.
func (s *Server) stream(w http.ResponseWriter, r *http.Request, f *feed, next int, opening string) {
	_, _ = fmt.Sscanf(r.Header.Get("Last-Event-ID"), "%d-0", &next)
	first := next
	s.mu.Lock()
	f.connections++
	drop := s.DropStream && f.connections == 1
	s.mu.Unlock()
	wake := make(chan struct{})
	defer close(wake)
	go func() {
		select {
		case <-r.Context().Done():
			s.changed.Broadcast()
		case <-wake:
		}
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	flusher := http.NewResponseController(w)
	_, _ = io.WriteString(w, ": connected\n\n"+opening)
	for flusher.Flush() == nil {
		s.mu.Lock()
		for next >= len(f.frames) && r.Context().Err() == nil {
			s.changed.Wait()
		}
		if r.Context().Err() != nil {
			s.mu.Unlock()
			return
		}
		frame := f.frames[next]
		s.mu.Unlock()
		if drop && next == first+1 {
			_, _ = io.WriteString(w, frame[:len(frame)/2])
			_ = flusher.Flush()
			panic(http.ErrAbortHandler)
		}
		_, _ = io.WriteString(w, frame)
		next++
	}
}

func (s *Server) evaluate(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	refused := s.RefuseEvaluations > 0
	if refused {
		s.RefuseEvaluations--
	}
	s.mu.Unlock()
	if refused {
		w.Header().Set("Retry-After", "1")
		refuse(w, 429, "rate_limit.custom_moment_evaluations", "An organization starts at most 10 evaluations a minute.")
		return
	}
	var in struct {
		Turns    []turn
		Expected []string
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	expected := map[string]bool{}
	for _, id := range in.Expected {
		expected[id] = true
	}
	fires, misses, wrong := []any{}, []any{}, []any{}
	for _, t := range in.Turns {
		fired := strings.Contains(t.Text, "budget")
		labelled := object{"turn": t.ID, "text": t.Text}
		if fired {
			fires = append(fires, object{"turn": t.ID, "text": t.Text, "at": t.End, "confidence": 0.9})
		}
		if fired && !expected[t.ID] {
			wrong = append(wrong, labelled)
		}
		if !fired && expected[t.ID] {
			misses = append(misses, labelled)
		}
	}
	near := []any{}
	for _, miss := range misses {
		near = append(near, object{"turn_id": miss.(object)["turn"], "score": 0.52, "threshold": 0.6, "reason": "below_threshold"})
	}
	answer(w, 200, object{
		"hits": len(expected) - len(misses), "expected": len(expected), "false_fires": len(wrong), "precision": nil,
		"misses": misses, "false": wrong, "fires": fires, "threshold": 0.6, "near_misses": near,
		"suggestion": "Name a counter-offer in when.", "stats": object{"turns": len(in.Turns), "fires": len(fires), "ms": 5},
	})
}

func (s *Server) audioSession(w http.ResponseWriter, r *http.Request) {
	answer(w, 201, object{
		"url":        "ws://" + r.Host + "/public/v1/conversations/" + r.PathValue("id") + "/audio?token=mock",
		"token":      "mock",
		"expires_at": time.Now().Add(time.Minute).UTC().Format(time.RFC3339),
	})
}

// ForgetBroken forgets the requests that broke the spec, for a test that means to send one.
func (s *Server) ForgetBroken() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.broken = nil
}
