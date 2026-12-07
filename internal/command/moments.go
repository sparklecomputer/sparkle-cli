package command

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sparklecomputer/sparkle-cli/internal/transcript"
	"github.com/sparklecomputer/sparkle-go/sparkle"
	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"
)

// momentFile is a custom moment with the conversations it is tested on.
type momentFile struct {
	path          string
	Name          string   `yaml:"name"`
	When          string   `yaml:"when"`
	NotWhen       string   `yaml:"not_when"`
	Timing        string   `yaml:"timing"`
	MinConfidence *float64 `yaml:"min_confidence"`
	Label         string   `yaml:"label"`
	Color         string   `yaml:"color"`
	Examples      *struct {
		Fire []string `yaml:"fire"`
		Skip []string `yaml:"skip"`
	} `yaml:"examples"`
	Tests []momentTest `yaml:"tests"`
}

type momentTest struct {
	Name  string       `yaml:"name"`
	Turns []testedTurn `yaml:"turns"`
}

type testedTurn struct {
	ID      string `yaml:"id"`
	Speaker string `yaml:"speaker"`
	Text    string `yaml:"text"`
	// Fire labels a turn the moment should fire on.
	Fire bool `yaml:"fire"`
	// Start is in seconds. Without one, the turn comes long enough after the last for both to count.
	Start *float64 `yaml:"start"`
}

func (a *app) moments() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "moments",
		Short:   "Work on custom moments kept as files",
		Example: "  sparkle moments test moments/*.yaml",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "test <files>",
		Short: "Check that custom moments fire on the turns they should",
		Long: `Run custom moments, written as YAML, over conversations whose turns say whether they should fire.
Nothing is saved. It fails when a moment misses a turn or fires on a wrong one, so it can guard a pull
request.

  name: pricing_objection
  when: The customer pushes back on price or asks for a discount.
  not_when: Price is only mentioned, or asked about without resistance.
  tests:
    - name: over budget
      turns:
        - speaker: Priya
          text: Is that per seat?
        - speaker: Tom
          text: Yes, billed yearly.
        - speaker: Priya
          text: That's well over our budget.
          fire: true

The file takes every field of a custom moment: examples (fire, skip), timing, min_confidence, label and
color. Turns are spaced so that each is judged on its own; give them a start, in seconds, to test the
timing too.

Each test is one evaluation, and an organization gets 10 a minute: this waits when it has to.`,
		Example: `  sparkle moments test moments/pricing_objection.yaml
  sparkle moments test moments/*.yaml
  SPARKLE_API_KEY=$KEY sparkle moments test moments/*.yaml --json`,
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) == 0 {
				return errors.New("give one or more YAML files")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error { return a.testMoments(cmd.Context(), args) },
	})
	return cmd
}

func (a *app) testMoments(ctx context.Context, args []string) error {
	files, err := readMomentFiles(args)
	if err != nil {
		return err
	}
	// evaluate retries by itself, to say what it waits for.
	client, err := a.client(sparkle.WithMaxRetries(0))
	if err != nil {
		return err
	}
	tests, failed, turns := 0, 0, 0
	for _, file := range files {
		for i, test := range file.Tests {
			params := file.evaluation(test)
			result, err := a.evaluate(ctx, client, params)
			name := cmp.Or(test.Name, "test "+strconv.Itoa(i+1))
			if err != nil {
				return fmt.Errorf("%s, %s: %w", file.path, name, err)
			}
			passed := len(result.Misses) == 0 && len(result.False) == 0
			tests++
			turns += result.Stats.Turns
			if !passed {
				failed++
			}
			if err := a.printTest(file, name, passed, params, result); err != nil {
				return err
			}
		}
	}
	a.out.Note("%s, %d failed. Used %s of your monthly allowance.", count(tests, "test"), failed, count(turns, "evaluated turn"))
	if failed > 0 {
		return errFailed
	}
	return nil
}

// readMomentFiles reads every file before any is tested, so a typo in the last costs no evaluation.
func readMomentFiles(args []string) ([]*momentFile, error) {
	var files []*momentFile
	for _, arg := range args {
		paths := []string{arg}
		// Windows leaves patterns to the command.
		if strings.ContainsAny(arg, "*?[") {
			if matches, err := filepath.Glob(arg); err == nil && len(matches) > 0 {
				paths = matches
			}
		}
		for _, path := range paths {
			file, err := readMomentFile(path)
			if err != nil {
				return nil, err
			}
			files = append(files, file)
		}
	}
	return files, nil
}

func readMomentFile(path string) (*momentFile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	file := &momentFile{path: path}
	decoder := yaml.NewDecoder(bytes.NewReader(b))
	decoder.KnownFields(true)
	if err := decoder.Decode(file); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if file.Name == "" || file.When == "" {
		return nil, fmt.Errorf("read %s: a custom moment needs a name and a when", path)
	}
	if len(file.Tests) == 0 {
		return nil, fmt.Errorf("read %s: it has no tests", path)
	}
	for i, test := range file.Tests {
		if len(test.Turns) == 0 {
			return nil, fmt.Errorf("read %s: test %d has no turns", path, i+1)
		}
		ids := map[string]bool{}
		for j := range test.Turns {
			turn := &test.Turns[j]
			if strings.TrimSpace(turn.Speaker) == "" || strings.TrimSpace(turn.Text) == "" {
				return nil, fmt.Errorf("read %s: test %d, turn %d needs a speaker and a text", path, i+1, j+1)
			}
			turn.ID = cmp.Or(turn.ID, "t"+strconv.Itoa(j+1))
			if ids[turn.ID] {
				return nil, fmt.Errorf("read %s: test %d has two turns with the id %s", path, i+1, turn.ID)
			}
			ids[turn.ID] = true
		}
	}
	return file, nil
}

// evaluation is the API request that runs one test.
func (f *momentFile) evaluation(test momentTest) sparkle.EvaluateCustomMomentDraftParams {
	params := sparkle.EvaluateCustomMomentDraftParams{
		Definition: sparkle.CreateCustomMomentParams{
			Name: f.Name, When: f.When, NotWhen: f.NotWhen, Timing: sparkle.Timing(f.Timing),
			MinConfidence: f.MinConfidence, Label: f.Label, Color: sparkle.Color(f.Color),
		},
		// Not nil: a test without a turn that fires expects none to.
		Expected: []string{},
	}
	if f.Examples != nil {
		params.Definition.Examples = &sparkle.MomentExamples{Fire: f.Examples.Fire, Skip: f.Examples.Skip}
	}
	// Past the longest settle and cooldown of the timing profile, so no turn joins or silences another.
	gap := 30.0
	if f.Timing == string(sparkle.TimingIdeas) {
		gap = 120
	}
	next := 0.0
	for _, t := range test.Turns {
		start := next
		if t.Start != nil {
			start = *t.Start
		}
		end := start + transcript.SpeakingTime(t.Text)
		next = end + gap
		params.Turns = append(params.Turns, newTurn(t.ID, t.Speaker, t.Text, start, end))
		if t.Fire {
			params.Expected = append(params.Expected, t.ID)
		}
	}
	return params
}

// evaluate waits out the evaluations' rate limit for as long as it takes, and tries twice more after
// other failures that may pass.
func (a *app) evaluate(
	ctx context.Context, client *sparkle.Client, params sparkle.EvaluateCustomMomentDraftParams,
) (*sparkle.CustomMomentEvaluation, error) {
	idempotencyKey := rand.Text()
	for failures := 0; ; {
		result, err := client.Moments.EvaluateDraft(ctx, params, sparkle.WithIdempotencyKey(idempotencyKey))
		var apiErr *sparkle.Error
		if !errors.As(err, &apiErr) {
			return result, err
		}
		var wait time.Duration
		switch {
		case apiErr.Status == 429:
			wait = cmp.Or(apiErr.RetryAfter, 10*time.Second)
			a.out.Note("Waiting %s: %s", wait.Round(time.Second), apiErr.Detail)
			// Nothing ran under the key, and the API may answer it with the same refusal again.
			idempotencyKey = rand.Text()
		// After a timeout the evaluation may still be running.
		case apiErr.Retryable() && apiErr.Code != sparkle.CodeTimeout && failures < 2:
			failures++
			wait = cmp.Or(apiErr.RetryAfter, time.Duration(failures)*2*time.Second)
		default:
			return nil, err
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return nil, errInterrupted
		}
	}
}

func (a *app) printTest(
	file *momentFile, name string, passed bool, params sparkle.EvaluateCustomMomentDraftParams,
	result *sparkle.CustomMomentEvaluation,
) error {
	if a.out.JSON {
		return a.out.Object(struct {
			File   string                          `json:"file"`
			Moment string                          `json:"moment"`
			Test   string                          `json:"test"`
			Passed bool                            `json:"passed"`
			Result *sparkle.CustomMomentEvaluation `json:"result"`
		}{file.path, file.Name, name, passed, result})
	}

	verdict := a.out.Good("pass")
	if !passed {
		verdict = a.out.Bad("FAIL")
	}
	a.out.Text("%s  %s, %s: %d of %d caught, %d false", verdict, file.Name, name,
		len(params.Expected)-len(result.Misses), len(params.Expected), len(result.False))
	for _, miss := range result.Misses {
		score := ""
		for _, near := range result.NearMisses {
			if near.TurnID == miss.Turn {
				score = fmt.Sprintf("  scored %.2f, needs %.2f", near.Score, near.Threshold)
			}
		}
		a.out.Text("      missed  %s  %q%s", miss.Turn, miss.Text, score)
	}
	for _, wrong := range result.False {
		a.out.Text("      false   %s  %q", wrong.Turn, wrong.Text)
	}
	if !passed && result.Suggestion != nil {
		a.out.Text("      try     %s", *result.Suggestion)
	}
	return nil
}
