package micpage

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sparklecomputer/sparkle-go/sparkle"
)

const host = "127.0.0.1:4321"

func serve(s *Server, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://"+host+path, strings.NewReader(body))
	for name, value := range headers {
		if name == "Host" {
			r.Host = value
		} else {
			r.Header.Set(name, value)
		}
	}
	w := httptest.NewRecorder()
	s.http.Handler.ServeHTTP(w, r)
	return w
}

func TestOnlyThePageIsLetIn(t *testing.T) {
	s := newServer(Config{Tab: true}, host)
	s.Ready(func(context.Context, sparkle.CreateAudioSessionParams) (*sparkle.AudioSession, error) {
		return &sparkle.AudioSession{URL: "wss://example.com"}, nil
	})
	const origin = "http://" + host
	tests := []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{"the page", map[string]string{"Origin": origin, "X-Sparkle-Token": s.token}, 201},
		{"another website", map[string]string{"Origin": "https://evil.example", "X-Sparkle-Token": s.token}, 403},
		{"another local page", map[string]string{"Origin": "http://127.0.0.1:3000", "X-Sparkle-Token": s.token}, 403},
		{"a page by another local name", map[string]string{"Origin": "http://localhost:4321", "X-Sparkle-Token": s.token}, 403},
		{"a request without an origin", map[string]string{"X-Sparkle-Token": s.token}, 403},
		{"a sandboxed page", map[string]string{"Origin": "null", "X-Sparkle-Token": s.token}, 403},
		{"no token", map[string]string{"Origin": origin}, 403},
		{"a wrong token", map[string]string{"Origin": origin, "X-Sparkle-Token": "guess"}, 403},
		{"a name pointed at this computer", map[string]string{"Host": "evil.example:4321", "Origin": origin, "X-Sparkle-Token": s.token}, 403},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := serve(s, "POST", "/session", `{"source":"local","sample_rate":48000}`, tt.headers)
			if w.Code != tt.want {
				t.Errorf("got %d, want %d", w.Code, tt.want)
			}
			if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
				t.Errorf("allows the origin %s", got)
			}
		})
	}

	if w := serve(s, "OPTIONS", "/session", "", map[string]string{"Origin": "https://evil.example"}); w.Code < 400 {
		t.Errorf("a preflight got %d", w.Code)
	}
	if w := serve(s, "GET", "/", "", map[string]string{"Host": "evil.example"}); w.Code != 403 {
		t.Errorf("the page under another host got %d", w.Code)
	}
	w := serve(s, "GET", "/", "", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), s.token) ||
		!strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Errorf("the page got %d with %v", w.Code, w.Header())
	}
}

func TestSessionsPassTheAPIsRefusalOn(t *testing.T) {
	s := newServer(Config{Language: "pt-BR"}, host)
	page := map[string]string{"Origin": "http://" + host, "X-Sparkle-Token": s.token}
	s.Ready(func(_ context.Context, params sparkle.CreateAudioSessionParams) (*sparkle.AudioSession, error) {
		if params.Source != sparkle.AudioLocal || params.Language != "pt-BR" || params.SampleRate != 16000 {
			t.Errorf("minted with %+v", params)
		}
		return nil, &sparkle.Error{Status: 409, Code: "conflict.audio_source_streaming", Detail: "Already streaming."}
	})

	w := serve(s, "POST", "/session", `{"source":"local","sample_rate":16000,"conversationId":"cnv_other"}`, page)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "conflict.audio_source_streaming") {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
	if w := serve(s, "POST", "/session", `{"source":"remote","sample_rate":16000}`, page); w.Code != 400 {
		t.Errorf("the tab without --tab got %d", w.Code)
	}
}

func TestPageLifecycle(t *testing.T) {
	var turns []string
	s, err := Listen(t.Context(), Config{OnTurn: func(turn Turn) { turns = append(turns, turn.Text) }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Ready(func(context.Context, sparkle.CreateAudioSessionParams) (*sparkle.AudioSession, error) {
		return &sparkle.AudioSession{}, nil
	})
	post := func(path, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "POST", "http://"+s.host+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", "http://"+s.host)
		req.Header.Set("X-Sparkle-Token", s.token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// A page closed before it records anything can be opened again.
	_ = post("/control", "").Body.Close()
	time.Sleep(reconnectGrace + 200*time.Millisecond)
	select {
	case <-s.Stopped():
		t.Fatal("stopped before it started")
	default:
	}

	control := post("/control", "")
	_ = post("/session", `{"source":"local","sample_rate":48000}`).Body.Close()
	<-s.Started()
	_ = post("/report", `{"type":"turn","turn":{"text":"Hello."}}`).Body.Close()
	s.RequestStop()
	line := make([]byte, 5)
	if _, err := io.ReadFull(control.Body, line); err != nil || string(line) != "stop\n" {
		t.Errorf("the page was told %q, %v", line, err)
	}
	if len(turns) != 1 || turns[0] != "Hello." {
		t.Errorf("got turns %v", turns)
	}

	// Closing the page ends the recording.
	_ = control.Body.Close()
	select {
	case <-s.Stopped():
	case <-time.After(reconnectGrace + 5*time.Second):
		t.Error("closing the page didn't stop the recording")
	}
}
