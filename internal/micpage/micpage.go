// Package micpage serves the web page that captures audio for `sparkle mic`, on this machine only.
//
// The page gets its audio from the browser and streams it to Sparkle itself, on sessions the CLI mints:
// it never holds the API key. Everything it asks of the CLI is a POST with the token from the page's
// URL fragment, which browsers send nowhere. Other websites, and pages on other local ports, don't
// have the token, and are refused by Host and Origin before it is looked at.
package micpage

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/sparklecomputer/sparkle-go/sparkle"
)

//go:embed assets
var assets embed.FS

// How long a closed page may take to come back before its recording counts as over.
const reconnectGrace = 2 * time.Second

// Config is what the page captures and whom it tells.
type Config struct {
	// Tab captures a meeting in another browser tab beside the microphone.
	Tab bool `json:"tab"`
	// Language is the language spoken, the API's default when empty.
	Language string `json:"-"`
	// OnTurn gets each finished turn, which Sparkle has stored already.
	OnTurn func(Turn) `json:"-"`
	// OnError gets what went wrong with a source: a device, or the API refusing it.
	OnError func(code, message string) `json:"-"`
}

// Turn is something said, as the audio socket reports it.
type Turn struct {
	ID      string                `json:"id"`
	Speaker sparkle.MomentSpeaker `json:"speaker"`
	Text    string                `json:"text"`
	// StartS and EndS are seconds on the conversation's clock.
	StartS float64 `json:"start_s"`
	EndS   float64 `json:"end_s"`
}

// Minter creates an audio session.
type Minter func(context.Context, sparkle.CreateAudioSessionParams) (*sparkle.AudioSession, error)

// Server serves one page for one recording.
type Server struct {
	config Config
	token  string
	host   string
	http   *http.Server

	// started closes when the page asks for its first session, which it does once it has the devices;
	// ready when there is a conversation to mint it for; stopped when the recording is over.
	started, ready, stopped        chan struct{}
	startOnce, readyOnce, stopOnce sync.Once
	stopRequested                  chan struct{}
	stopRequestOnce                sync.Once
	mint                           Minter

	mu    sync.Mutex
	pages int
}

// Listen starts serving the page on a free port of 127.0.0.1.
func Listen(ctx context.Context, config Config) (*Server, error) {
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("serve the microphone page: %w", err)
	}
	s := newServer(config, listener.Addr().String())
	go func() { _ = s.http.Serve(listener) }()
	return s, nil
}

func newServer(config Config, host string) *Server {
	s := &Server{
		config:        config,
		token:         rand.Text(),
		host:          host,
		started:       make(chan struct{}),
		ready:         make(chan struct{}),
		stopped:       make(chan struct{}),
		stopRequested: make(chan struct{}),
	}
	files, err := fs.Sub(assets, "assets")
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(files))
	mux.HandleFunc("POST /config", s.private(s.getConfig))
	mux.HandleFunc("POST /session", s.private(s.createSession))
	mux.HandleFunc("POST /report", s.private(s.report))
	mux.HandleFunc("POST /control", s.private(s.control))
	s.http = &http.Server{Handler: s.local(mux), ReadHeaderTimeout: 10 * time.Second}
	return s
}

// URL is the page's address, its token included.
func (s *Server) URL() string { return "http://" + s.host + "/#" + s.token }

// Started closes once the page has its devices and asks for a session.
func (s *Server) Started() <-chan struct{} { return s.started }

// Stopped closes once the recording is over, and the turns heard have been reported.
func (s *Server) Stopped() <-chan struct{} { return s.stopped }

// Ready lets the page have the sessions it asks for.
func (s *Server) Ready(mint Minter) {
	s.readyOnce.Do(func() {
		s.mint = mint
		close(s.ready)
	})
}

// RequestStop asks the page to stop recording.
func (s *Server) RequestStop() { s.stopRequestOnce.Do(func() { close(s.stopRequested) }) }

// Close stops serving. An open page stops recording and says so.
func (s *Server) Close() { _ = s.http.Close() }

// local refuses a request that wasn't made to this server by its address, as one from a website whose
// name was pointed at 127.0.0.1 would be, and keeps other sites from framing or reading the page.
func (s *Server) local(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != s.host {
			http.Error(w, "wrong host", http.StatusForbidden)
			return
		}
		h := w.Header()
		// The session's URL names the API's socket. Its worklet loads from a blob.
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self' blob:; worker-src blob:; style-src 'self'; "+
			"connect-src 'self' wss: ws://localhost:* ws://127.0.0.1:*; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// private lets only the page in.
func (s *Server) private(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "http://"+s.host {
			http.Error(w, "wrong origin", http.StatusForbidden)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Sparkle-Token")), []byte(s.token)) != 1 {
			http.Error(w, "wrong token", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		next(w, r)
	}
}

func (s *Server) getConfig(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.config)
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Source     sparkle.AudioSource `json:"source"`
		SampleRate int                 `json:"sample_rate"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	if request.Source != sparkle.AudioLocal && (request.Source != sparkle.AudioRemote || !s.config.Tab) {
		http.Error(w, "wrong source", http.StatusBadRequest)
		return
	}
	s.startOnce.Do(func() { close(s.started) })
	select {
	case <-s.ready:
	case <-r.Context().Done():
		return
	}

	session, err := s.mint(r.Context(), sparkle.CreateAudioSessionParams{
		Source: request.Source, SampleRate: request.SampleRate, Language: s.config.Language,
	})
	if err != nil {
		// The browser SDK decides on a retry by the API's own status and code.
		problem := map[string]any{"code": "audio.session_failed", "detail": err.Error()}
		status := http.StatusBadGateway
		var apiErr *sparkle.Error
		if errors.As(err, &apiErr) {
			problem["code"], problem["detail"] = apiErr.Code, apiErr.Detail
			if apiErr.Status >= 400 {
				status = apiErr.Status
			}
		}
		problem["status"] = status
		writeJSON(w, status, problem)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"url": session.URL})
}

// report takes what happens on the page: a turn, an error, or the end of the recording.
func (s *Server) report(w http.ResponseWriter, r *http.Request) {
	var report struct {
		Type    string `json:"type"`
		Turn    Turn   `json:"turn"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	switch report.Type {
	case "turn":
		s.config.OnTurn(report.Turn)
	case "error":
		s.config.OnError(report.Code, report.Message)
	case "stopped":
		s.stop()
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) stop() { s.stopOnce.Do(func() { close(s.stopped) }) }

// control is a response the page keeps open: "stop" arrives on it when the recording should end, and
// its closing tells each side that the other has gone.
func (s *Server) control(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.pages++
	s.mu.Unlock()
	defer s.pageClosed()

	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusOK)
	flush := http.NewResponseController(w).Flush
	if flush() != nil {
		return
	}
	select {
	case <-s.stopRequested:
		_, _ = w.Write([]byte("stop\n"))
		_ = flush()
		<-r.Context().Done()
	case <-r.Context().Done():
	}
}

func (s *Server) pageClosed() {
	s.mu.Lock()
	s.pages--
	s.mu.Unlock()
	time.AfterFunc(reconnectGrace, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		select {
		case <-s.started:
			if s.pages == 0 {
				s.stop()
			}
		default:
			// Nothing was recording yet: the page can be opened again.
		}
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
