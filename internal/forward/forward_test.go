package forward

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sparklecomputer/sparkle-go/sparkle"
)

func TestQueueGoesOnPastAHangingServer(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Sparkle-Event") == "hang" {
			<-release
		}
	}))
	defer server.Close()
	defer close(release)
	f, err := New(server.URL, "whsec_test")
	if err != nil {
		t.Fatal(err)
	}
	f.Timeout = 50 * time.Millisecond

	var results []Result
	q := f.Start(t.Context(), func(r Result) { results = append(results, r) })
	for _, eventType := range []sparkle.EventType{"hang", "answer"} {
		if !q.Add(&sparkle.Event{Type: eventType}) {
			t.Errorf("%s wasn't queued", eventType)
		}
	}
	q.Close()

	if len(results) != 2 || results[0].Error != "no answer in 50ms" || results[1].Status != http.StatusOK {
		t.Errorf("got %+v", results)
	}
}

func TestQueueDoesNotBlockOrOutliveItsContext(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer server.Close()
	f, err := New(server.URL, "whsec_test")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	q := f.Start(ctx, func(r Result) { t.Errorf("reported %+v", r) })

	added := 0
	for range queueSize + 2 {
		if q.Add(&sparkle.Event{}) {
			added++
		}
	}
	if added > queueSize+1 {
		t.Errorf("queued %d events", added)
	}

	cancel()
	q.Close()
}
