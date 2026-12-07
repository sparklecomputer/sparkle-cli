package command

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/sparklecomputer/sparkle-cli/internal/credentials"
	"github.com/sparklecomputer/sparkle-go/sparkle"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func (a *app) login() *cobra.Command {
	var fromStdin bool
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Save an API key on this computer",
		Long: `Save an API key in the OS keychain, or in a file only you can read where there is none.

A test key and a live key are kept side by side. Commands use the test key unless you add --live.`,
		Example: `  sparkle login
  sparkle login --live
  op read "op://dev/sparkle/key" | sparkle login --api-key-stdin`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			value, err := a.readKey(cmd.Context(), fromStdin)
			if err != nil {
				return err
			}
			k := key{value: value}
			if err := a.checkKey(k); err != nil {
				return err
			}
			client, err := a.newClient(k)
			if err != nil {
				return err
			}
			me, err := client.Me.Get(cmd.Context())
			if err != nil {
				return fmt.Errorf("check the key: %w", err)
			}
			store, err := a.store()
			if err != nil {
				return err
			}
			name := credentials.TestKey
			if a.live {
				name = credentials.LiveKey
			}
			if k.source, err = store.Set(name, value); err != nil {
				return fmt.Errorf("save the key: %w", err)
			}
			if err := a.printIdentity(k, me); err != nil || a.out.JSON {
				return err
			}
			if a.Getenv("SPARKLE_API_KEY") != "" {
				a.out.Note("SPARKLE_API_KEY is set, and commands use it before the key you just saved.")
			}
			a.out.Note("\nNext, type a conversation and watch its moments: sparkle chat\n" +
				"Or get your test events on localhost: sparkle listen --forward-to localhost:3000/sparkle")
			return nil
		},
	}
	cmd.Flags().BoolVar(&fromStdin, "api-key-stdin", false, "read the key from standard input, without a prompt")
	return cmd
}

// readKey reads a key from standard input, or one typed without echo.
func (a *app) readKey(ctx context.Context, fromStdin bool) (string, error) {
	file, _ := a.In.(*os.File)
	switch {
	case fromStdin:
		raw, err := io.ReadAll(io.LimitReader(a.In, 4096))
		if err != nil {
			return "", fmt.Errorf("read the key: %w", err)
		}
		value := strings.TrimSpace(string(raw))
		if value == "" {
			return "", wrongUsage("--api-key-stdin: standard input is empty")
		}
		return value, nil
	case !a.InTerminal || file == nil:
		return "", wrongUsage("there is no terminal to ask for the key on. Pipe it in with --api-key-stdin, or set SPARKLE_API_KEY instead of logging in")
	}

	environment := "test"
	if a.live {
		environment = "live"
	}
	a.out.Note("Create a %s key at %s", environment, keysURL)
	_, _ = fmt.Fprint(a.Err, "Paste it here (it stays hidden): ")
	defer func() { _, _ = fmt.Fprintln(a.Err) }()
	// An interrupt doesn't end the read, which has turned the terminal's echo off.
	fd := int(file.Fd())
	state, err := term.GetState(fd)
	if err != nil {
		return "", err
	}
	type read struct {
		typed []byte
		err   error
	}
	done := make(chan read, 1)
	go func() {
		typed, err := term.ReadPassword(fd)
		done <- read{typed, err}
	}()
	select {
	case r := <-done:
		return strings.TrimSpace(string(r.typed)), r.err
	case <-ctx.Done():
		_ = term.Restore(fd, state)
		return "", errInterrupted
	}
}

func (a *app) logout() *cobra.Command {
	return &cobra.Command{
		Use:     "logout",
		Short:   "Forget the API keys saved on this computer",
		Long:    "Forget the saved test and live keys. They keep working elsewhere: revoke them in the dashboard.",
		Example: "  sparkle logout",
		Args:    cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			store, err := a.store()
			if err != nil {
				return err
			}
			forgot := []string{}
			for _, k := range []struct{ name, environment string }{{credentials.TestKey, "test"}, {credentials.LiveKey, "live"}} {
				found, err := store.Delete(k.name)
				if err != nil {
					return err
				}
				if found {
					forgot = append(forgot, k.environment)
				}
			}
			switch {
			case a.out.JSON:
				return a.out.Object(map[string]any{"forgot": forgot})
			case len(forgot) == 0:
				a.out.Text("No key was saved.")
			default:
				a.out.Text("Forgot your %s key. Revoke it at %s if you no longer need it.", strings.Join(forgot, " and "), keysURL)
			}
			return nil
		},
	}
}

func (a *app) whoami() *cobra.Command {
	return &cobra.Command{
		Use:     "whoami",
		Short:   "Show which API key is in use, and check that it works",
		Example: "  sparkle whoami\n  sparkle whoami --live",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			k, err := a.findKey()
			if err != nil {
				return err
			}
			client, err := a.newClient(k)
			if err != nil {
				return err
			}
			me, err := client.Me.Get(cmd.Context())
			if err != nil {
				return err
			}
			return a.printIdentity(k, me)
		},
	}
}

func (a *app) printIdentity(k key, me *sparkle.Principal) error {
	if a.out.JSON {
		return a.out.Object(map[string]any{
			"organization_id": me.OrganizationID,
			"environment":     k.environment(),
			"role":            me.Role,
			"key_id":          me.PrincipalID,
			"key_source":      k.source,
		})
	}
	a.printSetting("Organization", me.OrganizationID)
	a.printSetting("Environment", string(k.environment()))
	a.printSetting("Key", fmt.Sprintf("%s, %s, from %s", me.PrincipalID, me.Role, k.source))
	return nil
}
