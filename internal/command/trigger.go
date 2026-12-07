package command

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sparklecomputer/sparkle-cli/internal/sample"
	"github.com/spf13/cobra"
)

func (a *app) trigger() *cobra.Command {
	var forwardTo string
	types := sample.Types()
	cmd := &cobra.Command{
		Use:   "trigger <event> --forward-to <url>",
		Short: "Send a signed sample event to your webhook handler",
		Long: `Send a sample event to your own server, signed like a real webhook. It works offline, without an API
key.

Events: ` + strings.Join(types, ", ") + `

Your handler needs the signing secret: set SPARKLE_WEBHOOK_SECRET to what "sparkle secret" prints.`,
		Example: `  sparkle trigger moment.detected --forward-to localhost:3000/sparkle
  sparkle trigger conversation.ended --forward-to localhost:3000/sparkle`,
		ValidArgs: types,
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 || !slices.Contains(types, args[0]) {
				return fmt.Errorf("give one event: %s", strings.Join(types, ", "))
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if forwardTo == "" {
				return wrongUsage("say where to send it, such as --forward-to localhost:3000/sparkle")
			}
			forwarder, err := a.forwarder(forwardTo)
			if err != nil {
				return err
			}
			event, err := sample.Event(args[0])
			if err != nil {
				return err
			}
			result := forwarder.Send(cmd.Context(), event)
			a.printForward(result)
			switch {
			case result.OK():
				return nil
			case result.Status == 0:
				a.out.Note("Is your server running at %s?", result.URL)
			case result.Status == 400 || result.Status == 401 || result.Status == 403:
				a.out.Note("If your handler refused the signature, give it the secret `sparkle secret` prints.")
			default:
				a.out.Note("Sparkle takes any 2xx as received.")
			}
			return errFailed
		},
	}
	addForwardTo(cmd, &forwardTo)
	return cmd
}

func (a *app) secret() *cobra.Command {
	return &cobra.Command{
		Use:   "secret",
		Short: "Print the secret that signs forwarded events",
		Long: `Print the webhook signing secret of this computer, which signs what --forward-to sends. It is made once
and stays the same. SPARKLE_WEBHOOK_SECRET, when set, is used instead.

It prints the bare secret when piped too, for scripts. Use --json for JSON.`,
		Example: `  sparkle secret
  echo "SPARKLE_WEBHOOK_SECRET=$(sparkle secret)" >> .env`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			secret, err := a.signingSecret()
			if err != nil {
				return err
			}
			if a.json {
				return a.out.Object(map[string]string{"secret": secret})
			}
			a.out.Text("%s", secret)
			return nil
		},
	}
}
