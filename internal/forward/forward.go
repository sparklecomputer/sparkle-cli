// Package forward sends events to a developer's own server as Sparkle's webhooks would arrive there,
// signed with a secret of the CLI's.
package forward

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sparklecomputer/sparkle-go/sparkle"
)

// Forwarder sends events to one URL.
type Forwarder struct {
	URL string
	// Timeout is how long to wait for an answer: 30 seconds, as Sparkle does.
	Timeout time.Duration
	secret  string
	client  *http.Client
}

// How far a server may fall behind before it misses events.
const queueSize = 1000

// Queue sends events in order, one at a time, without holding up whoever adds them.
type Queue struct {
	events chan *sparkle.Event
	done   chan struct{}
}

// Start returns a queue that sends until ctx ends, and reports each result.
func (f *Forwarder) Start(ctx context.Context, report func(Result)) *Queue {
	q := &Queue{events: make(chan *sparkle.Event, queueSize), done: make(chan struct{})}
	go func() {
		defer close(q.done)
		for event := range q.events {
			if ctx.Err() != nil {
				continue
			}
			if result := f.Send(ctx, event); ctx.Err() == nil {
				report(result)
			}
		}
	}()
	return q
}

// Add queues an event, and reports false when the server is too far behind to get it.
func (q *Queue) Add(event *sparkle.Event) bool {
	select {
	case q.events <- event:
		return true
	default:
		return false
	}
}

// Close waits for the queued events to be sent, or for the queue's context to end.
func (q *Queue) Close() {
	close(q.events)
	<-q.done
}

// Result is what became of one event.
type Result struct {
	EventID   string            `json:"event_id"`
	EventType sparkle.EventType `json:"event_type"`
	URL       string            `json:"url"`
	// Status is the HTTP status; 0 when no response arrived, and Error then says why.
	Status     int    `json:"status,omitzero"`
	Error      string `json:"error,omitzero"`
	DurationMS int64  `json:"duration_ms"`
}

// OK reports whether the server took the event, which takes a 2xx.
func (r Result) OK() bool { return r.Status >= 200 && r.Status < 300 }

// New returns a forwarder to target, a URL whose http:// may be left out, that signs with secret.
func New(target, secret string) (*Forwarder, error) {
	if !strings.Contains(target, "://") {
		target = "http://" + target
	}
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("%q is not a URL such as localhost:3000/sparkle", target)
	}
	return &Forwarder{
		URL:     u.String(),
		Timeout: 30 * time.Second,
		secret:  secret,
		client: &http.Client{
			// As Sparkle's deliveries don't.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// Send posts an event once, its body the event's JSON as it arrived, and waits for the answer.
func (f *Forwarder) Send(ctx context.Context, event *sparkle.Event) Result {
	result := Result{EventID: event.ID, EventType: event.Type, URL: f.URL}
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, f.Timeout)
	defer cancel()
	status, err := f.post(ctx, event.Type, event.Raw)
	result.DurationMS = time.Since(started).Milliseconds()
	result.Status = status
	if errors.Is(err, context.DeadlineExceeded) {
		result.Error = fmt.Sprintf("no answer in %s", f.Timeout)
	} else if err != nil {
		// The URL is in the result already.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		result.Error = err.Error()
	}
	return result
}

func (f *Forwarder) post(ctx context.Context, eventType sparkle.EventType, body json.RawMessage) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.URL, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Sparkle-Webhooks/1.0")
	req.Header.Set("Sparkle-Event", string(eventType))
	req.Header.Set("Sparkle-Delivery", "whd_cli"+strings.ToLower(rand.Text()[:17]))
	req.Header.Set("Sparkle-Signature", sparkle.SignWebhook(body, f.secret, time.Now()))
	resp, err := f.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	// Read what a handler usually answers, so that the connection is used again.
	_, _ = io.CopyN(io.Discard, resp.Body, 64<<10)
	return resp.StatusCode, nil
}
