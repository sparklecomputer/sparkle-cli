package command

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sparklecomputer/sparkle-cli/internal/transcript"
	"github.com/sparklecomputer/sparkle-go/sparkle"
	"github.com/spf13/cobra"
)

const (
	maxFileBytes = 32 << 20
	// A call this long is worth a word about its minutes before it starts.
	longCall = 10 * time.Minute
)

const transcriptHelp = `The file is WebVTT, SRT, plain text with one "Name: what they said" per line, or JSON: Sparkle's turns, or
a list of utterances from a note-taker or a transcription service. Use - for standard input.`

func (a *app) play() *cobra.Command {
	var speed float64
	var forwardTo string
	cmd := &cobra.Command{
		Use:   "play <file|->",
		Short: "Play a transcript as a live call and watch its moments",
		Long: `Play a transcript as a live call, each line sent when it would have been said.

` + transcriptHelp + `

A call counts its full length toward your minutes at any speed. Ctrl-C ends it early, and only what
was played counts.`,
		Example: `  sparkle play call.vtt
  sparkle play call.srt --speed 4
  sparkle play call.txt --forward-to localhost:3000/sparkle
  pbpaste | sparkle play -`,
		Args: oneFile,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !(speed > 0 && speed <= 100) {
				return wrongUsage("--speed is a number above 0 and up to 100")
			}
			forwarder, err := a.forwarder(forwardTo)
			if err != nil {
				return err
			}
			call, err := a.readCall(args[0])
			if err != nil {
				return err
			}
			client, err := a.client()
			if err != nil {
				return err
			}
			a.noteMinutes(call, " at any speed")
			return a.converse(cmd.Context(), client, call.title, forwarder, func(ctx context.Context, s *session) error {
				return s.playTurns(ctx, call.turns, speed)
			})
		},
	}
	cmd.Flags().Float64Var(&speed, "speed", 1, "how many times faster than real time to play")
	addForwardTo(cmd, &forwardTo)
	return cmd
}

func (a *app) importFile() *cobra.Command {
	return &cobra.Command{
		Use:   "import <file|->",
		Short: "Send a finished call at once and list its moments",
		Long: `Send a whole transcript at once. Sparkle finds the moments a live call would have had.

` + transcriptHelp + `

Ctrl-C stops watching. The import itself goes on.`,
		Example: `  sparkle import call.vtt
  sparkle import call.json | jq -r 'select(.type == "moment.detected") | .data.text'`,
		Args: oneFile,
		RunE: func(cmd *cobra.Command, args []string) error {
			call, err := a.readCall(args[0])
			if err != nil {
				return err
			}
			client, err := a.client()
			if err != nil {
				return err
			}
			a.noteMinutes(call, "")
			imported, err := client.Conversations.Import(cmd.Context(), sparkle.ImportConversationParams{
				Title: call.title, Turns: call.turns,
			})
			if err != nil {
				return fmt.Errorf("import the transcript: %w", err)
			}
			a.printConversation(imported.Conversation.ID)
			return a.follow(cmd.Context(), client, imported.Conversation.ID, nil)
		},
	}
}

func oneFile(_ *cobra.Command, args []string) error {
	if len(args) != 1 {
		return errors.New("give one transcript file, or - for standard input")
	}
	return nil
}

func addForwardTo(cmd *cobra.Command, target *string) {
	cmd.Flags().StringVar(target, "forward-to", "",
		"send each event to this URL as a webhook, signed with the secret \"sparkle secret\" prints")
}

// playTurns sends each turn when it would have been said. The turns keep the transcript's own times,
// moved so that the first starts with the conversation: Sparkle's clock follows the turns, so any
// speed gives the same moments.
func (s *session) playTurns(ctx context.Context, turns []sparkle.TurnInput, speed float64) error {
	turns = slices.Clone(turns)
	offset := turns[0].Start
	slices.SortStableFunc(turns, func(x, y sparkle.TurnInput) int { return cmp.Compare(x.End, y.End) })
	for _, turn := range turns {
		at := turn.Start
		turn.Start, turn.End = transcript.Round(turn.Start-offset), transcript.Round(turn.End-offset)
		due := s.started.Add(time.Duration(turn.End / speed * float64(time.Second)))
		select {
		case <-time.After(time.Until(due)):
		case <-ctx.Done():
			return ctx.Err()
		}
		s.printTurn(at, cmp.Or(turn.Name, turn.Speaker), turn.Text, turn)
		s.send(turn)
	}
	return nil
}

// call is a transcript as the API takes it, its turns final and in start order.
type call struct {
	title string
	turns []sparkle.TurnInput
}

func (a *app) readCall(path string) (*call, error) {
	file, title := a.In, "Standard input"
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		file, title = f, filepath.Base(path)
	} else if a.InTerminal {
		a.out.Note("Paste a transcript, then press Ctrl-D (Ctrl-Z and Enter on Windows).")
	}
	body, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxFileBytes {
		return nil, fmt.Errorf("%s is over 32 MB, which is no transcript", path)
	}
	t, err := transcript.Read(body)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	lines := slices.DeleteFunc(t.Lines, func(l transcript.Line) bool { return !l.Final })
	if len(lines) == 0 {
		return nil, fmt.Errorf("read %s: every turn is partial, and only final ones are read", path)
	}
	slices.SortStableFunc(lines, func(x, y transcript.Line) int { return cmp.Compare(x.Start, y.Start) })
	ownIDs := map[string]bool{"": true}
	for _, l := range lines {
		ownIDs[l.ID] = true
	}
	c := &call{title: truncate(cmp.Or(t.Title, title), 200)}
	for i, l := range lines {
		turn := newTurn(l.ID, cmp.Or(l.Name, l.Speaker), l.Text, max(0, l.Start), max(0, l.Start, l.End))
		turn.Speaker, turn.Name = l.Speaker, l.Name
		if l.Channel != "" {
			turn.Channel = sparkle.Channel(l.Channel)
		}
		// Two turns under one ID would replace each other, so the file's own IDs are used only when each
		// turn has one.
		if len(ownIDs) != len(lines)+1 {
			turn.ID = "t" + strconv.Itoa(i+1)
		}
		c.turns = append(c.turns, turn)
	}
	return c, nil
}

// newTurn is a final turn of the speaker called name. As in the dashboard, only You is at the
// microphone.
func newTurn(id, name, text string, start, end float64) sparkle.TurnInput {
	channel := sparkle.ChannelRemote
	if strings.EqualFold(name, "you") {
		channel = sparkle.ChannelMic
	}
	return sparkle.TurnInput{
		ID: id, Final: true, Speaker: transcript.Key(name), Name: name, Channel: channel,
		Start: transcript.Round(start), End: transcript.Round(end), Text: text,
	}
}

func truncate(s string, runes int) string {
	if r := []rune(s); len(r) > runes {
		return string(r[:runes])
	}
	return s
}

// length is what the call counts toward the month's minutes: its span, or its words at 150 a minute if
// that is longer.
func (c *call) length() time.Duration {
	words, end := 0, 0.0
	for _, turn := range c.turns {
		words += len(strings.Fields(turn.Text))
		end = max(end, turn.End)
	}
	seconds := max(end-c.turns[0].Start, float64(words)/150*60)
	return time.Duration(seconds * float64(time.Second))
}

func (a *app) noteMinutes(c *call, qualifier string) {
	length := c.length()
	if length < longCall {
		return
	}
	minutes := count(int((length + time.Minute - 1).Minutes()), "minute")
	if a.live {
		a.out.Note("This call is billed as %s%s. Ctrl-C to stop.", minutes, qualifier)
	} else {
		a.out.Note("This call uses %s of your monthly test minutes%s. Ctrl-C to stop.", minutes, qualifier)
	}
}
