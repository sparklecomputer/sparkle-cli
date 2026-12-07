// Package command is the sparkle command line.
package command

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strings"

	"charm.land/fang/v2"
	"charm.land/lipgloss/v2"
	"github.com/sparklecomputer/sparkle-cli/internal/credentials"
	"github.com/sparklecomputer/sparkle-cli/internal/forward"
	"github.com/sparklecomputer/sparkle-cli/internal/output"
	"github.com/sparklecomputer/sparkle-go/sparkle"
	"github.com/spf13/cobra"
)

const keysURL = "https://app.sparkle.ai/settings/api-keys"

// Exit codes.
const (
	exitFailure     = 1
	exitUsage       = 2
	exitInterrupted = 130
)

// Env is where a command runs. Terminal says whether each of the standard streams is one.
type Env struct {
	In          io.Reader
	Out, Err    io.Writer
	InTerminal  bool
	OutTerminal bool
	Getenv      func(string) string
	OpenBrowser func(ctx context.Context, url string) error
	// Version is the release's, set by its build; the module's own when empty.
	Version string
}

// app is one run of the command line.
type app struct {
	Env
	out  *output.Output
	json bool
	live bool
	// err is what the command returned.
	err error
}

var (
	// errFailed ends a command whose output already says what failed.
	errFailed = errors.New("failed")
	// errInterrupted ends a command its user stopped before it was done.
	errInterrupted = errors.New("interrupted")
)

// usageError is a command given wrongly.
type usageError struct{ error }

func wrongUsage(message string) error { return usageError{errors.New(message)} }

// Run runs the command line and returns its exit code. ctx ends when the user interrupts it.
func Run(ctx context.Context, env Env, args []string) int {
	a := &app{Env: env, out: output.New(env.Out, env.Err)}
	parsed := false
	root := a.root()
	root.PersistentPreRun = func(*cobra.Command, []string) {
		parsed = true
		a.out.JSON = a.json || !env.OutTerminal
		a.out.Color = env.OutTerminal && env.Getenv("NO_COLOR") == "" && env.Getenv("TERM") != "dumb" &&
			(os.PathSeparator == '/' || env.Getenv("WT_SESSION") != "")
	}
	root.SetArgs(args)
	root.SetIn(env.In)
	root.SetOut(env.Out)
	root.SetErr(env.Err)
	a.captureErrors(root)

	// Fang styles the help. Errors are printed here, with what to do next.
	err := fang.Execute(ctx, root, fang.WithVersion(root.Version), fang.WithoutManpage(),
		fang.WithColorSchemeFunc(colorScheme), fang.WithErrorHandler(func(io.Writer, fang.Styles, error) {}))
	err = cmp.Or(err, a.err)
	var usage usageError
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errFailed):
		return exitFailure
	case errors.Is(err, errInterrupted), ctx.Err() != nil && errors.Is(err, ctx.Err()):
		return exitInterrupted
	case !parsed || errors.As(err, &usage):
		cmd, _, _ := root.Find(args)
		a.noteError(err, fmt.Sprintf("Run `%s --help` for examples.", cmd.CommandPath()))
		return exitUsage
	}
	a.noteError(err, nextStep(err))
	return exitFailure
}

// captureErrors keeps each command's error from fang, which would ask the terminal for its colors to
// print it, and could take what the user types next for the answer.
func (a *app) captureErrors(cmd *cobra.Command) {
	if run := cmd.RunE; run != nil {
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			a.err = run(cmd, args)
			return nil
		}
	}
	for _, sub := range cmd.Commands() {
		a.captureErrors(sub)
	}
}

// noteError prints an error and what to do next, each of which can have several lines.
func (a *app) noteError(err error, next string) {
	mark := a.out.Bad("✗ ")
	for line := range strings.Lines(strings.TrimSpace(err.Error()) + "\n" + next) {
		a.out.Note("%s%s", mark, strings.TrimRight(line, "\r\n"))
		mark = ""
	}
}

func colorScheme(c lipgloss.LightDarkFunc) fang.ColorScheme {
	scheme := fang.DefaultColorScheme(c)
	violet := c(lipgloss.Color("#7b5cff"), lipgloss.Color("#9c92ff"))
	scheme.Codeblock = lipgloss.NoColor{}
	scheme.Title, scheme.Program, scheme.Command = violet, violet, violet
	return scheme
}

func (a *app) root() *cobra.Command {
	root := &cobra.Command{
		Use:   "sparkle",
		Short: "Get Sparkle's webhooks on localhost, and play conversations to it",
		Long: `Get Sparkle's events as signed webhooks on localhost, without a tunnel, and play conversations to it to
make some.

Start with a test key, which is never billed:

  sparkle login
  sparkle chat`,
		Example: `  sparkle listen --forward-to localhost:3000/sparkle
  sparkle play call.vtt --speed 2
  sparkle trigger moment.detected --forward-to localhost:3000/sparkle
  sparkle play call.vtt | jq 'select(.type == "moment.detected") | .data.kind'`,
		Version:       a.version(),
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.PersistentFlags().BoolVar(&a.json, "json", false, "print JSON, as when the output is piped")
	root.PersistentFlags().BoolVar(&a.live, "live", false, "use your live key: the conversations you start are billed")
	root.AddCommand(
		a.login(), a.logout(), a.whoami(), a.doctor(), a.listen(), a.play(), a.chat(), a.mic(), a.importFile(), a.moments(), a.trigger(), a.secret(),
	)
	return root
}

func (a *app) version() string {
	if a.Version != "" {
		return a.Version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return strings.TrimPrefix(info.Main.Version, "v")
	}
	return "unknown"
}

func (a *app) store() (*credentials.Store, error) {
	return credentials.Open(a.Getenv("SPARKLE_CONFIG_DIR"))
}

// key is an API key and where it came from. It has no exported field, so nothing prints it by chance.
type key struct {
	value  string
	source string
}

func (k key) environment() sparkle.Environment {
	if strings.HasPrefix(k.value, "spk_live_") {
		return sparkle.EnvironmentLive
	}
	return sparkle.EnvironmentTest
}

// checkKey refuses a key --live doesn't agree with, and anything that isn't an API key.
func (a *app) checkKey(k key) error {
	switch {
	case !strings.HasPrefix(k.value, "spk_test_") && !strings.HasPrefix(k.value, "spk_live_"):
		return fmt.Errorf("that isn't an API key: one starts with spk_test_ or spk_live_. Create one at %s", keysURL)
	case k.environment() == sparkle.EnvironmentLive && !a.live:
		return errors.New("this is a live key, and its conversations are billed. Add --live to use it, or use a test key")
	case k.environment() == sparkle.EnvironmentTest && a.live:
		return errors.New("--live needs a live key, and this is a test key")
	}
	return nil
}

func (a *app) findKey() (key, error) {
	if value := strings.TrimSpace(a.Getenv("SPARKLE_API_KEY")); value != "" {
		k := key{value, "SPARKLE_API_KEY"}
		if err := a.checkKey(k); err != nil {
			return key{}, fmt.Errorf("SPARKLE_API_KEY: %w", err)
		}
		return k, nil
	}
	store, err := a.store()
	if err != nil {
		return key{}, err
	}
	name, login, environment := credentials.TestKey, "sparkle login", "test"
	if a.live {
		name, login, environment = credentials.LiveKey, "sparkle login --live", "live"
	}
	value, source, err := store.Get(name)
	if err != nil {
		return key{}, err
	}
	if value == "" {
		return key{}, &noKeyError{login, environment}
	}
	return key{value, source}, nil
}

type noKeyError struct{ login, environment string }

func (e *noKeyError) Error() string { return "no " + e.environment + " API key yet" }

func (a *app) newClient(k key, opts ...sparkle.ClientOption) (*sparkle.Client, error) {
	return sparkle.New(append(opts, sparkle.WithAPIKey(k.value), sparkle.WithBaseURL(a.Getenv("SPARKLE_BASE_URL")))...)
}

// client is the API with the key in use.
func (a *app) client(opts ...sparkle.ClientOption) (*sparkle.Client, error) {
	k, err := a.findKey()
	if err != nil {
		return nil, err
	}
	return a.newClient(k, opts...)
}

// signingSecret signs what the CLI forwards.
func (a *app) signingSecret() (string, error) {
	if secret := a.Getenv("SPARKLE_WEBHOOK_SECRET"); secret != "" {
		return secret, nil
	}
	store, err := a.store()
	if err != nil {
		return "", err
	}
	return store.Secret()
}

// forwarder sends events to target, or is nil when target is empty.
func (a *app) forwarder(target string) (*forward.Forwarder, error) {
	if target == "" {
		return nil, nil
	}
	secret, err := a.signingSecret()
	if err != nil {
		return nil, err
	}
	f, err := forward.New(target, secret)
	if err != nil {
		return nil, usageError{err}
	}
	return f, nil
}

// nextStep says what to do about an error.
func nextStep(err error) string {
	var noKey *noKeyError
	if errors.As(err, &noKey) {
		return fmt.Sprintf("1. Create a %s key: %s\n2. Run `%s` and paste it.\nIn CI, set SPARKLE_API_KEY instead.",
			noKey.environment, keysURL, noKey.login)
	}
	var apiErr *sparkle.Error
	if !errors.As(err, &apiErr) {
		return ""
	}
	switch {
	case apiErr.Code == "audio.not_configured":
		return "This server transcribes no audio. Type the conversation with `sparkle chat` instead."
	case apiErr.Code == "rate_limit.event_streams":
		return "Stop another `sparkle listen`."
	case apiErr.Status == 0:
		return "Check your connection, and SPARKLE_BASE_URL if you set it, then try again."
	case apiErr.Status == 401:
		return "The key may have been revoked. Create one at " + keysURL + ", then run `sparkle login`."
	case strings.HasPrefix(apiErr.Code, "limit."):
		return "See your plan's limits at https://app.sparkle.ai/settings/billing."
	case apiErr.Status == 403:
		return "The key's role or scopes don't allow this. Use an editor key: " + keysURL
	case apiErr.Retryable():
		return "Try again in a moment."
	}
	return ""
}
