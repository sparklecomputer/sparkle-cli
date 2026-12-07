package command

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/sparklecomputer/sparkle-cli/internal/forward"
	"github.com/sparklecomputer/sparkle-cli/internal/transcript"
	"github.com/sparklecomputer/sparkle-go/sparkle"
)

// How long to wait for a conversation to end, and for its last moments after that. An interrupted
// command waits less for the moments.
const (
	endTimeout         = 20 * time.Second
	settleTimeout      = time.Minute
	interruptedTimeout = 10 * time.Second
)

// At most 80 requests a minute, under the 120 the Free plan allows a key.
const sendInterval = 750 * time.Millisecond

// errEnded stops a session whose conversation ended some other way, such as in the dashboard.
var errEnded = errors.New("the conversation was ended elsewhere")

// session is a live conversation the command talks to.
type session struct {
	*app
	client *sparkle.Client
	id     string
	// started is time zero of the conversation's clock.
	started time.Time
	turns   chan sparkle.TurnInput
}

// send queues a turn. Turns that queue up while a request is under way go together in the next.
func (s *session) send(turn sparkle.TurnInput) { s.turns <- turn }

// converse creates a conversation, runs feed to fill it, and prints and forwards its events until it
// has ended. feed's context ends when the user interrupts the command or the conversation can't go on.
//
// Whatever happens, the conversation is ended: left live, it would count as running until it has been
// idle for an hour. That is why its requests outlive an interrupt.
func (a *app) converse(
	ctx context.Context, client *sparkle.Client, title string, forwarder *forward.Forwarder,
	feed func(context.Context, *session) error,
) error {
	detached := context.WithoutCancel(ctx)
	createCtx, cancelCreate := context.WithTimeout(detached, endTimeout)
	defer cancelCreate()
	created, err := client.Conversations.Create(createCtx, sparkle.CreateConversationParams{Title: title})
	if err != nil {
		return fmt.Errorf("create the conversation: %w", err)
	}
	s := &session{
		app: a, client: client, id: created.Conversation.ID, started: time.Now(), turns: make(chan sparkle.TurnInput, 1000),
	}
	a.printConversation(s.id)

	feedCtx, stopFeed := context.WithCancelCause(ctx)
	defer stopFeed(nil)
	sendCtx, cancelSend := context.WithCancel(detached)
	defer cancelSend()
	sent := make(chan error, 1)
	go func() { sent <- s.sendTurns(sendCtx, stopFeed) }()
	streamCtx, cancelStream := context.WithCancel(detached)
	defer cancelStream()
	followed := make(chan error, 1)
	go func() {
		err := a.follow(streamCtx, client, s.id, forwarder)
		if err == nil {
			stopFeed(errEnded)
		} else {
			stopFeed(err)
		}
		followed <- err
	}()

	feedErr := feed(feedCtx, s)
	if feedCtx.Err() != nil && errors.Is(feedErr, context.Canceled) {
		feedErr = context.Cause(feedCtx)
	}
	close(s.turns)
	interrupted := ctx.Err() != nil
	if interrupted {
		a.out.Note("Ending the conversation. Ctrl-C again quits at once.")
	}

	endTimer := time.AfterFunc(endTimeout, cancelSend)
	defer endTimer.Stop()
	sendErr := <-sent
	endCtx, cancelEnd := context.WithTimeout(detached, endTimeout)
	defer cancelEnd()
	if _, err := client.Conversations.End(endCtx, s.id); err != nil {
		a.out.Note("Couldn't end %s. It ends by itself once it has been idle for an hour.", s.id)
		return errors.Join(sendErr, fmt.Errorf("end the conversation: %w", err))
	}

	wait := settleTimeout
	if interrupted {
		wait = interruptedTimeout
	} else {
		// Nothing is live any more, so an interrupt from here on only stops the watching.
		defer context.AfterFunc(ctx, cancelStream)()
	}
	streamTimer := time.AfterFunc(wait, cancelStream)
	defer streamTimer.Stop()
	followErr := <-followed
	switch {
	case sendErr != nil:
		return sendErr
	case ctx.Err() != nil:
		return errInterrupted
	case feedErr != nil:
		return feedErr
	case errors.Is(followErr, context.Canceled):
		return fmt.Errorf("the conversation ended, but its last moments took longer than %s", wait)
	}
	return followErr
}

// sendTurns sends what is queued until the queue closes. After a failure it stops the feed and drops
// the rest.
func (s *session) sendTurns(ctx context.Context, stopFeed context.CancelCauseFunc) error {
	var failure error
	for turn := range s.turns {
		batch := []sparkle.TurnInput{turn}
		for len(s.turns) > 0 {
			batch = append(batch, <-s.turns)
		}
		if failure != nil {
			continue
		}
		if err := s.client.Conversations.Turns.Send(ctx, s.id, batch); err != nil {
			failure = fmt.Errorf("send the turns: %w", err)
			stopFeed(failure)
			continue
		}
		time.Sleep(sendInterval)
	}
	return failure
}

// follow prints and forwards a conversation's events until it has ended.
func (a *app) follow(ctx context.Context, client *sparkle.Client, id string, forwarder *forward.Forwarder) error {
	forward, finish := a.startForwarding(ctx, forwarder)
	defer finish()
	for event, err := range client.Conversations.Stream(ctx, id, nil) {
		if err != nil {
			return fmt.Errorf("follow the conversation: %w", err)
		}
		if err := a.printEvent(event); err != nil {
			return err
		}
		forward(event)
	}
	return nil
}

// startForwarding returns what sends events on, which does nothing without a forwarder, and what waits
// for them.
func (a *app) startForwarding(ctx context.Context, f *forward.Forwarder) (send func(*sparkle.Event), finish func()) {
	if f == nil {
		return func(*sparkle.Event) {}, func() {}
	}
	queue := f.Start(ctx, a.printForward)
	return func(event *sparkle.Event) {
		if !queue.Add(event) {
			a.out.Note("Your server is too far behind, so it won't get %s %s.", event.Type, event.ID)
		}
	}, queue.Close
}

func (a *app) printConversation(id string) {
	if a.out.JSON {
		_ = a.out.Object(map[string]string{"type": "cli.conversation", "conversation_id": id})
		return
	}
	a.out.Note("Conversation %s", id)
}

// printTurn prints something said at a time of the transcript, in seconds.
func (a *app) printTurn(at float64, name, text string, turn any) {
	if a.out.JSON {
		_ = a.out.Object(map[string]any{"type": "cli.turn", "turn": turn})
		return
	}
	a.out.Text("%s  %-8s %s", a.out.Dim(transcript.Clock(at)), name, text)
}

func (a *app) printEvent(event *sparkle.Event) error {
	if a.out.JSON {
		return a.out.Raw(event.Raw)
	}
	switch data := event.Data.(type) {
	case *sparkle.Moment:
		kind, what := a.describe(data)
		a.out.Text("       %s  %s", kind, what)
	case *sparkle.ConversationEnded:
		a.out.Note("Ended with %s.", count(data.Summary.MomentsCount, "moment"))
	}
	return nil
}

// describe is a moment's kind, styled, and what happened.
func (a *app) describe(m *sparkle.Moment) (kind any, what string) {
	kind = a.out.Accent(fmt.Sprintf("◆ %-17s", m.Kind))
	if m.Title != nil {
		return kind, *m.Title
	}
	return kind, m.Speaker.String() + ": " + m.Text
}

func (a *app) printForward(result forward.Result) {
	if a.out.JSON {
		_ = a.out.Object(struct {
			Type string `json:"type"`
			forward.Result
		}{"cli.forward", result})
		return
	}
	outcome := a.out.Good(strconv.Itoa(result.Status))
	if result.Status == 0 {
		outcome = a.out.Bad(result.Error)
	} else if !result.OK() {
		outcome = a.out.Bad(strconv.Itoa(result.Status))
	}
	a.out.Text("       → %s  %s  %s", result.EventType, outcome, a.out.Dim(fmt.Sprintf("%dms", result.DurationMS)))
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}
