// Package transcript reads a transcript whose format nobody declares: Sparkle's own turns JSON, other
// JSON holding a list of utterances, WebVTT, SRT, or plain text with one "Speaker: line" per
// utterance.
//
// It reads them as Sparkle's webhook connections and dashboard do, so a file splits into the same
// turns wherever it is given. Keep it in step with them: its tests hold the same cases.
package transcript

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Line is one utterance, timed in seconds from the transcript's own zero.
type Line struct {
	// ID is the sender's own ID for the utterance, empty when it gave none.
	ID string
	// Final is false only for a Sparkle turn sent as partial.
	Final bool
	// Speaker is a stable key for who spoke; Name how they are called.
	Speaker string
	Name    string
	// Channel is set only by Sparkle's turns JSON.
	Channel    string
	Start, End float64
	Text       string
}

// Transcript is what a file holds: its utterances and, for a JSON object, its title.
type Transcript struct {
	Lines []Line
	Title string
}

// Read reads body as the transcript it holds. Its errors are written for whoever gave the file.
func Read(body []byte) (*Transcript, error) {
	text := bytes.TrimSpace(bytes.TrimPrefix(body, []byte("\xef\xbb\xbf")))
	if len(text) == 0 {
		return nil, errors.New("the transcript is empty")
	}
	if text[0] == '{' || text[0] == '[' {
		doc, ok := decodeJSON(text)
		switch {
		case ok:
			return readJSON(doc)
		case text[0] == '{':
			return nil, errors.New("the transcript is not valid JSON")
		}
		// "[0:01] Ana: …" is plain text that opens with a bracket.
	}
	lines, err := readText(string(text))
	if err != nil {
		return nil, err
	}
	return &Transcript{Lines: lines}, nil
}

// decodeJSON decodes text as one JSON value, numbers kept as json.Number, and reports whether it was
// one and nothing after it.
func decodeJSON(text []byte) (any, bool) {
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.UseNumber()
	var doc any
	if err := decoder.Decode(&doc); err != nil {
		return nil, false
	}
	_, err := decoder.Token()
	return doc, errors.Is(err, io.EOF)
}

// The keys a JSON object's utterances are found under, in the order they are looked for. An array
// under any of them is a list of utterances; text under a text key is a transcript in a text format;
// an object is looked into in turn, two levels down at most.
var (
	containerKeys = []string{
		"turns", "utterances", "segments", "sentences", "transcript", "results", "data", "text", "vtt", "srt",
	}
	textKeys = []string{"transcript", "text", "vtt", "srt"}
)

const maxDepth = 2

func readJSON(doc any) (*Transcript, error) {
	t := &Transcript{}
	if obj, ok := doc.(map[string]any); ok {
		t.Title, _ = obj["title"].(string)
	}
	var err error
	t.Lines, err = find(doc, 0)
	if err != nil {
		return nil, err
	}
	if len(t.Lines) == 0 {
		return nil, errors.New("found no list of utterances in the JSON. Put them in a top-level array or under " +
			"turns, utterances, segments or sentences, each with a speaker and its text")
	}
	return t, nil
}

// find looks for utterances in v, depth objects down, and returns the first list it finds.
func find(v any, depth int) ([]Line, error) {
	switch v := v.(type) {
	case []any:
		return readUtterances(v), nil
	case map[string]any:
		for _, key := range containerKeys {
			if lines, err := findKey(key, v[key], depth); len(lines) > 0 || err != nil {
				return lines, err
			}
		}
	}
	return nil, nil
}

func findKey(key string, value any, depth int) ([]Line, error) {
	switch value := value.(type) {
	case string:
		if text := strings.TrimSpace(value); text != "" && slices.Contains(textKeys, key) {
			return readText(text)
		}
	case []any:
		return readUtterances(value), nil
	case map[string]any:
		if depth < maxDepth {
			return find(value, depth+1)
		}
	}
	return nil, nil
}

// readUtterances reads the objects of a list that have text as utterances, skipping the rest. A list
// whose every utterance carries id, final and channel is Sparkle's own turns, read as sent.
func readUtterances(items []any) []Line {
	var objects []map[string]any
	sparkle := true
	for _, item := range items {
		obj, ok := item.(map[string]any)
		if !ok || textOf(obj, "text", "transcript") == "" {
			continue
		}
		objects = append(objects, obj)
		_, final := obj["final"].(bool)
		_, channel := obj["channel"].(string)
		sparkle = sparkle && final && channel && textOf(obj, "id") != ""
	}
	lines := make([]Line, len(objects))
	for i, obj := range objects {
		lines[i] = utterance(obj, sparkle)
	}
	return place(lines)
}

// utterance reads one utterance. Outside Sparkle's own turns, a numbered speaker is named "Speaker N",
// a named one without a key is keyed by the name, and one with neither is "Speaker".
func utterance(obj map[string]any, sparkle bool) Line {
	l := Line{
		ID:      textOf(obj, "id"),
		Final:   true,
		Speaker: textOf(obj, "speaker"),
		Name:    textOf(obj, "speaker_name", "name"),
		Start:   seconds(obj, "start", "start_s", "start_time", "start_ms"),
		End:     seconds(obj, "end", "end_s", "end_time", "end_ms"),
		Text:    strings.TrimSpace(textOf(obj, "text", "transcript")),
	}
	if sparkle {
		l.Final, _ = obj["final"].(bool)
		l.Channel, _ = obj["channel"].(string)
		return l
	}
	_, numbered := obj["speaker"].(json.Number)
	switch {
	case l.Speaker != "" && l.Name == "" && numbered:
		l.Name = "Speaker " + l.Speaker
	case l.Speaker != "" && l.Name == "":
		l.Name = l.Speaker
	case l.Speaker == "" && l.Name != "":
		l.Speaker = Key(l.Name)
	case l.Speaker == "":
		l.Speaker, l.Name = "speaker", "Speaker"
	}
	return l
}

// textOf is the first of keys whose value is a non-empty string or a number, as text.
func textOf(obj map[string]any, keys ...string) string {
	for _, key := range keys {
		switch v := obj[key].(type) {
		case string:
			if v != "" {
				return v
			}
		case json.Number:
			return v.String()
		}
	}
	return ""
}

// seconds is the first of keys holding a time, in seconds: a number, or text holding a number or a
// clock. A key ending in _ms holds milliseconds. NaN when none holds one.
func seconds(obj map[string]any, keys ...string) float64 {
	for _, key := range keys {
		var n float64
		var err error
		switch v := obj[key].(type) {
		case json.Number:
			n, err = v.Float64()
		case string:
			if n, err = strconv.ParseFloat(strings.TrimSpace(v), 64); err != nil {
				n, err = parseClock(strings.TrimSpace(v)), nil
			}
		default:
			continue
		}
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			continue
		}
		if strings.HasSuffix(key, "_ms") {
			n /= 1000
		}
		return Round(n)
	}
	return math.NaN()
}

func readText(text string) ([]Line, error) {
	if strings.HasPrefix(text, "WEBVTT") || looksLikeSRT(text) {
		if lines := parseCues(text); len(lines) > 0 {
			return lines, nil
		}
		return nil, errors.New("the subtitles have no timed cue with text")
	}
	if lines := parsePlain(text); len(lines) > 0 {
		return lines, nil
	}
	return nil, errors.New(`no line starts with a speaker's name and a colon, such as "Ana: Let's ship on Friday."`)
}

var newlines = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// looksLikeSRT reports whether text opens with an SRT cue: its number, then its timing line.
func looksLikeSRT(text string) bool {
	rows := strings.SplitN(newlines.Replace(text), "\n", 3)
	if len(rows) < 2 {
		return false
	}
	_, err := strconv.Atoi(strings.TrimSpace(rows[0]))
	return err == nil && strings.Contains(rows[1], "-->")
}

var (
	speakerPrefix = regexp.MustCompile(`^([^:\[\]<>]{1,64}?):\s+(.+)$`)
	voiceTag      = regexp.MustCompile(`^<v(?:\.[^\s>]*)?\s+([^>]+)>`)
	anyTag        = regexp.MustCompile(`<[^>]*>`)
	blankLines    = regexp.MustCompile(`\n{2,}`)
	// The space after the colon keeps a continuation line that starts with a time or a URL from
	// reading as a new speaker.
	plainLine = regexp.MustCompile(`^(?:\[(\d+(?::\d{1,2}){1,2})\]\s*)?([^:\[\]]{1,64}?):\s+(.+)$`)
)

// parseCues reads WebVTT or SRT: one cue per utterance, its text prefixed with "Speaker Name: ", as
// Zoom writes it. A cue without a speaker continues the previous one's; WebVTT voice tags (<v Name>)
// work too. Cues it can't time are skipped.
func parseCues(text string) []Line {
	var lines []Line
	speaker := "Speaker"
	for _, block := range blankLines.Split(newlines.Replace(text), -1) {
		rows := strings.Split(block, "\n")
		timing, start, end := cueTimes(rows)
		if timing == -1 {
			continue
		}
		body := strings.TrimSpace(strings.Join(rows[timing+1:], " "))
		if voice := voiceTag.FindStringSubmatch(body); voice != nil {
			speaker = strings.TrimSpace(voice[1])
		}
		body = strings.TrimSpace(anyTag.ReplaceAllString(body, ""))
		if prefixed := speakerPrefix.FindStringSubmatch(body); prefixed != nil {
			speaker = strings.TrimSpace(prefixed[1])
			body = strings.TrimSpace(prefixed[2])
		}
		if body != "" {
			lines = append(lines, named(speaker, body, start, max(end, start)))
		}
	}
	return lines
}

// cueTimes finds a cue's timing line among its rows and reads it: the line's index, then the cue's
// start and end. The index is -1 when the cue has no timing line, or one it can't read.
func cueTimes(rows []string) (int, float64, float64) {
	for i, row := range rows {
		from, to, found := strings.Cut(row, "-->")
		if !found {
			continue
		}
		start, end := parseClock(strings.TrimSpace(from)), math.NaN()
		if fields := strings.Fields(to); len(fields) > 0 {
			end = parseClock(fields[0])
		}
		if math.IsNaN(start) || math.IsNaN(end) {
			return -1, 0, 0
		}
		return i, start, end
	}
	return -1, 0, 0
}

// parsePlain reads "Name: text" per line, each optionally led by an [m:ss] or [h:mm:ss] stamp. A line
// without a speaker continues the utterance before it; lines before the first speaker are dropped.
func parsePlain(text string) []Line {
	var lines []Line
	for raw := range strings.SplitSeq(newlines.Replace(text), "\n") {
		line := strings.TrimSpace(raw)
		if m := plainLine.FindStringSubmatch(line); m != nil {
			stamp := math.NaN()
			if m[1] != "" {
				stamp = parseClock(m[1])
			}
			lines = append(lines, named(strings.TrimSpace(m[2]), strings.TrimSpace(m[3]), stamp, math.NaN()))
		} else if line != "" && len(lines) > 0 {
			lines[len(lines)-1].Text += " " + line
		}
	}
	return place(lines)
}

// SplitSpeaker splits "Name: text", and returns an empty name for a line without one.
func SplitSpeaker(line string) (name, text string) {
	line = strings.TrimSpace(line)
	if m := plainLine.FindStringSubmatch(line); m != nil {
		return strings.TrimSpace(m[2]), strings.TrimSpace(m[3])
	}
	return "", line
}

// Key is a speaker's key, made from the name so that the same person keeps one across a transcript.
func Key(name string) string {
	return strings.Join(strings.Fields(strings.ToLower(name)), "-")
}

func named(name, text string, start, end float64) Line {
	return Line{Final: true, Speaker: Key(name), Name: name, Start: start, End: end, Text: text}
}

const wordsPerSecond = 2.5

// Round keeps a time to the millisecond.
func Round(seconds float64) float64 {
	return math.Round(seconds*1000) / 1000
}

// SpeakingTime is how long text takes to say, in seconds.
func SpeakingTime(text string) float64 {
	return Round(float64(len(strings.Fields(text))) / wordsPerSecond)
}

// place times the lines whose start or end is NaN: an untimed line starts where the one before it
// ended, and a line without an end lasts as long as its words take, cut short by the next line's start.
func place(lines []Line) []Line {
	clock := 0.0
	for i := range lines {
		l := &lines[i]
		if math.IsNaN(l.Start) {
			l.Start = clock
		}
		if math.IsNaN(l.End) {
			l.End = Round(l.Start + SpeakingTime(l.Text))
			if i+1 < len(lines) {
				if next := lines[i+1].Start; !math.IsNaN(next) && next > l.Start {
					l.End = min(l.End, next)
				}
			}
		}
		clock = l.End
	}
	return lines
}

// parseClock reads h:mm:ss.ttt, mm:ss.ttt or m:ss, with a comma or a dot before the fraction, as
// seconds; NaN when it is none of them.
func parseClock(value string) float64 {
	parts := strings.Split(strings.Replace(value, ",", ".", 1), ":")
	if len(parts) < 2 || len(parts) > 3 {
		return math.NaN()
	}
	total := 0.0
	for _, part := range parts {
		n, err := strconv.ParseFloat(part, 64)
		if err != nil || !(n >= 0) || math.IsInf(n, 0) {
			return math.NaN()
		}
		total = total*60 + n
	}
	return Round(total)
}

// Clock writes seconds as mm:ss, or h:mm:ss from an hour on.
func Clock(seconds float64) string {
	s := int(max(0, seconds))
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%02d:%02d", s/60, s%60)
}
