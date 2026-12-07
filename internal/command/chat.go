package command

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sparklecomputer/sparkle-cli/internal/output"
	"github.com/sparklecomputer/sparkle-cli/internal/transcript"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func (a *app) chat() *cobra.Command {
	var speaker, forwardTo string
	cmd := &cobra.Command{
		Use:   "chat",
		Short: "Type a conversation and watch its moments appear",
		Long: `Type a conversation line by line. Start a line with a name to speak as someone else: "Dana: I'll send
it tonight." speaks as Dana, and so do the lines after it.

A request shows up at once. A decision waits about 5 seconds, in case someone objects.

Lines piped in are sent as they arrive, so your own speech-to-text can feed it.`,
		Example: `  sparkle chat
  sparkle chat --as Sam --forward-to localhost:3000/sparkle
  my-transcriber | sparkle chat`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(speaker) == "" {
				return wrongUsage("--as needs a name")
			}
			forwarder, err := a.forwarder(forwardTo)
			if err != nil {
				return err
			}
			client, err := a.client()
			if err != nil {
				return err
			}
			err = a.converse(cmd.Context(), client, "sparkle chat", forwarder, func(ctx context.Context, s *session) error {
				return s.chatLines(ctx, speaker)
			})
			if errors.Is(err, errInterrupted) && a.InTerminal {
				// Ctrl-C is how a chat is meant to end.
				return nil
			}
			return err
		},
	}
	cmd.Flags().StringVar(&speaker, "as", "You", "the name you start speaking as")
	addForwardTo(cmd, &forwardTo)
	return cmd
}

// lineReader reads a line typed or piped in, after a prompt where there is one.
type lineReader func(prompt string) (string, error)

func (s *session) chatLines(ctx context.Context, speaker string) error {
	readLine, restore, err := s.openPrompt()
	if err != nil {
		return err
	}
	defer restore()

	lines := make(chan string)
	var readErr error
	speakers := make(chan string, 1)
	speakers <- speaker
	go func() {
		defer close(lines)
		for speaker := range speakers {
			var line string
			if line, readErr = readLine(output.Clean(speaker) + "> "); readErr != nil && line == "" {
				return
			}
			select {
			case lines <- line:
			case <-ctx.Done():
				return
			}
		}
	}()

	end := 0.0
	n := 0
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case line, ok := <-lines:
			if !ok {
				if errors.Is(readErr, io.EOF) {
					return nil
				}
				return readErr
			}
			name, text := splitSpeaker(line)
			if name != "" {
				speaker = name
			}
			speakers <- speaker
			if text == "" {
				continue
			}
			// It was said up to now, or after the line before it when they come faster than speech.
			length := transcript.SpeakingTime(text)
			start := max(end, time.Since(s.started).Seconds()-length)
			end = start + length
			n++
			turn := newTurn("t"+strconv.Itoa(n), speaker, text, start, end)
			if s.out.JSON || !s.prompts() {
				s.printTurn(turn.Start, turn.Name, turn.Text, turn)
			}
			s.send(turn)
		}
	}
}

// splitSpeaker is the speaker a line switches to, if any, and what they say. "Dana:" alone only
// switches.
func splitSpeaker(line string) (name, text string) {
	line = strings.TrimSpace(line)
	if name, ok := strings.CutSuffix(line, ":"); ok && name != "" && !strings.ContainsAny(name, ":[]") && len(name) <= 64 {
		return strings.TrimSpace(name), ""
	}
	return transcript.SplitSpeaker(line)
}

// prompts reports whether there is a terminal to type a conversation in.
func (a *app) prompts() bool { return a.InTerminal && a.OutTerminal && !a.out.JSON }

// openPrompt returns how to read lines. On a terminal, what others print appears above the line being
// typed, until restore.
func (s *session) openPrompt() (readLine lineReader, restore func(), err error) {
	file, _ := s.In.(*os.File)
	if !s.prompts() || file == nil {
		in := bufio.NewReader(s.In)
		return func(string) (string, error) { return in.ReadString('\n') }, func() {}, nil
	}

	s.out.Note("Type what is said. \"Dana: …\" speaks as Dana. Ctrl-C ends the conversation.")
	fd := int(file.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return nil, nil, err
	}
	terminal := term.NewTerminal(struct {
		io.Reader
		io.Writer
	}{s.In, s.Out}, "")
	if width, height, err := term.GetSize(fd); err == nil && width > 0 {
		_ = terminal.SetSize(width, height)
	}
	restoreOutput := s.out.Redirect(terminal)
	return func(prompt string) (string, error) {
			terminal.SetPrompt(prompt)
			return terminal.ReadLine()
		}, func() {
			restoreOutput()
			_ = term.Restore(fd, state)
			_, _ = io.WriteString(s.Out, "\n")
		}, nil
}
