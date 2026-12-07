package command

import (
	"errors"
	"strings"
	"time"

	"github.com/sparklecomputer/sparkle-go/sparkle"
	"github.com/spf13/cobra"
)

func (a *app) listen() *cobra.Command {
	var forwardTo string
	cmd := &cobra.Command{
		Use:   "listen",
		Short: "Get your organization's test events, on localhost if you like",
		Long: `Show the events of every test conversation in your organization as they happen, from now on. With
--forward-to, send each one to your own server as Sparkle's webhooks would arrive there. No tunnel or
webhook endpoint is needed.

It is for development, and needs a test key. For live events, use webhooks, which are retried.

Your handler verifies them with the secret "sparkle secret" prints. Each event is sent once, in order.
When your server fails or doesn't answer within 30 seconds, the next event is sent all the same.`,
		Example: `  sparkle listen --forward-to localhost:3000/sparkle
  sparkle listen
  sparkle listen | jq -r 'select(.type == "moment.detected") | .data.text'`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			if a.live || strings.HasPrefix(strings.TrimSpace(a.Getenv("SPARKLE_API_KEY")), "spk_live_") {
				return errors.New("listen follows test events only. Use a test key here, and webhooks for live events")
			}
			forwarder, err := a.forwarder(forwardTo)
			if err != nil {
				return err
			}
			client, err := a.client()
			if err != nil {
				return err
			}
			forward, finish := a.startForwarding(ctx, forwarder)
			defer finish()

			for event, err := range client.Events.Stream(ctx, &sparkle.EventStreamParams{
				OnConnection: a.connectionNotes(forwardTo),
			}) {
				switch {
				case ctx.Err() != nil:
					// Ctrl-C is how listening ends.
					return nil
				case err != nil:
					return err
				}
				if event.Type == sparkle.EventStreamReset {
					a.out.Note("%s", a.out.Bad("Some events were missed, and Sparkle no longer holds them. Listening goes on from here."))
				} else {
					forward(event)
				}
				if err := a.printListened(event); err != nil {
					return err
				}
			}
			return nil
		},
	}
	addForwardTo(cmd, &forwardTo)
	// Still understood, to say why it doesn't work here.
	cmd.Flags().BoolVar(&a.live, "live", false, "")
	_ = cmd.Flags().MarkHidden("live")
	return cmd
}

// connectionNotes says when listening starts, and when it can't go on for now and then does. A
// connection that only drops is resumed without losing an event, so it isn't worth a line.
func (a *app) connectionNotes(forwardTo string) func(error) {
	connected, waiting := false, false
	return func(err error) {
		var apiErr *sparkle.Error
		switch {
		case err == nil && !connected:
			connected, waiting = true, false
			if forwardTo == "" {
				a.out.Note("Listening to test events. Ctrl-C stops.")
			} else {
				a.out.Note("Forwarding test events to %s. Ctrl-C stops.", forwardTo)
			}
		case err == nil && waiting:
			waiting = false
			a.out.Note("Connected again.")
		case errors.As(err, &apiErr) && !waiting:
			waiting = true
			if apiErr.Code == "rate_limit.event_streams" {
				a.out.Note("Too many listeners: %s. This one starts when another stops.", apiErr.Detail)
			} else {
				a.out.Note("Can't reach Sparkle, and trying again until it answers: %v", err)
			}
		}
	}
}

func (a *app) printListened(event *sparkle.Event) error {
	if a.out.JSON {
		return a.out.Raw(event.Raw)
	}
	at := a.out.Dim(time.Now().Format(time.TimeOnly))
	switch data := event.Data.(type) {
	case *sparkle.Moment:
		kind, what := a.describe(data)
		a.out.Text("%s  %s  %s", at, kind, what)
	case *sparkle.Conversation:
		a.out.Text("%s  %s  %s %s", at, event.Type, data.ID, data.Title)
	case *sparkle.ConversationEnded:
		a.out.Text("%s  %s  %s %s, %s", at, event.Type, data.Conversation.ID, data.Conversation.Title,
			count(data.Summary.MomentsCount, "moment"))
	case *sparkle.DeletedConversation:
		a.out.Text("%s  %s  %s", at, event.Type, data.ID)
	case *sparkle.StreamReset:
	default:
		a.out.Text("%s  %s  %s", at, event.Type, event.ID)
	}
	return nil
}
