package command

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/sparklecomputer/sparkle-cli/internal/micpage"
	"github.com/sparklecomputer/sparkle-go/sparkle"
	"github.com/spf13/cobra"
)

// Longer than the page waits for its last turns.
const micStopTimeout = 7 * time.Second

func (a *app) mic() *cobra.Command {
	var tab, noBrowser bool
	var language, forwardTo string
	cmd := &cobra.Command{
		Use:   "mic",
		Short: "Talk into your microphone and watch moments appear",
		Long: `Open a page in your browser that streams your microphone to Sparkle. The transcript and its moments
print here as you talk. Stop on the page, or with Ctrl-C.

The page is served on this computer only and never has your API key. Sparkle stores no audio, only the
transcript. The microphone counts toward your transcription minutes, and so does --tab, separately.`,
		Example: `  sparkle mic
  sparkle mic --tab
  sparkle mic --language pt-BR --forward-to localhost:3000/sparkle`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			forwarder, err := a.forwarder(forwardTo)
			if err != nil {
				return err
			}
			client, err := a.client()
			if err != nil {
				return err
			}
			var turns atomic.Int64
			var failure atomic.Pointer[string]
			page, err := micpage.Listen(cmd.Context(), micpage.Config{
				Tab:      tab,
				Language: language,
				OnTurn: func(turn micpage.Turn) {
					turns.Add(1)
					a.printTurn(turn.StartS, turn.Speaker.String(), turn.Text, turn)
				},
				OnError: func(code, message string) {
					failure.Store(&message)
					a.out.Note("%s (%s)", message, code)
				},
			})
			if err != nil {
				return err
			}
			defer page.Close()
			a.openPage(cmd.Context(), page.URL(), noBrowser)

			// Nothing is live until there is something to hear.
			select {
			case <-page.Started():
			case <-cmd.Context().Done():
				return errInterrupted
			}
			err = a.converse(cmd.Context(), client, "sparkle mic", forwarder, func(ctx context.Context, s *session) error {
				page.Ready(func(ctx context.Context, params sparkle.CreateAudioSessionParams) (*sparkle.AudioSession, error) {
					return client.Conversations.Audio.CreateSession(ctx, s.id, params)
				})
				select {
				case <-page.Stopped():
				case <-ctx.Done():
					page.RequestStop()
					select {
					case <-page.Stopped():
					case <-time.After(micStopTimeout):
					}
					return ctx.Err()
				}
				return nil
			})
			if errors.Is(err, errInterrupted) {
				// Ctrl-C is how a recording is meant to end.
				err = nil
			}
			if message := failure.Load(); err == nil && message != nil && turns.Load() == 0 {
				return fmt.Errorf("nothing was recorded: %s", *message)
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&tab, "tab", false, "also capture a meeting in another browser tab (Chrome and Edge)")
	cmd.Flags().StringVar(&language, "language", "", "the code of the language spoken, such as pt-BR, or multi to detect it (default en)")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "print the page's address instead of opening it")
	addForwardTo(cmd, &forwardTo)
	return cmd
}

func (a *app) openPage(ctx context.Context, url string, noBrowser bool) {
	if !noBrowser {
		if err := a.OpenBrowser(ctx, url); err == nil {
			a.out.Note("Click Start in your browser. If no page opened, open this one:")
		} else {
			a.out.Note("Couldn't open a browser. Open this page and click Start:")
		}
	} else {
		a.out.Note("Open this page and click Start:")
	}
	a.out.Note("  %s", url)
}
