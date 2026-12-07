// Package output prints what the commands find: text on a terminal, one JSON object per line
// elsewhere. Everything it prints is cleaned first, because transcripts and API responses can carry
// terminal control sequences.
package output

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// Output prints results to one writer and everything else, such as progress, to another. It is safe
// for concurrent use.
type Output struct {
	// JSON prints results as JSON instead of text.
	JSON bool
	// Color styles text results.
	Color bool

	mu      sync.Mutex
	results io.Writer
	notes   io.Writer
}

// New returns an Output that prints results and notes to their writers.
func New(results, notes io.Writer) *Output {
	return &Output{results: results, notes: notes}
}

// Redirect sends both results and notes to w until the function it returns is called, for a prompt
// that has to redraw itself around what is printed.
func (o *Output) Redirect(w io.Writer) (restore func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	results, notes := o.results, o.notes
	o.results, o.notes = w, w
	return func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.results, o.notes = results, notes
	}
}

// Note prints a line that isn't a result. The format's own newlines stay; those in its arguments
// don't.
func (o *Output) Note(format string, args ...any) {
	o.print(false, format, args)
}

// Text prints a line of a text result, as Note does.
func (o *Output) Text(format string, args ...any) {
	o.print(true, format, args)
}

func (o *Output) print(result bool, format string, args []any) {
	for i, arg := range args {
		switch arg := arg.(type) {
		case string:
			args[i] = Clean(arg)
		case error:
			args[i] = Clean(arg.Error())
		case fmt.Stringer:
			args[i] = Clean(arg.String())
		case styled:
			args[i] = string(arg)
		}
	}
	line := fmt.Sprintf(format, args...)
	o.mu.Lock()
	defer o.mu.Unlock()
	w := o.notes
	if result {
		w = o.results
	}
	// Nothing can be done about a closed terminal or pipe here.
	_, _ = io.WriteString(w, line+"\n")
}

// Object prints v as one line of JSON.
func (o *Output) Object(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return o.Raw(b)
}

// Raw prints JSON as one line, keeping its fields as they are.
func (o *Output) Raw(raw json.RawMessage) error {
	var line bytes.Buffer
	if err := json.Compact(&line, raw); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	_, err := io.WriteString(o.results, escapeJSON(line.String())+"\n")
	return err
}

type styled string

// Accent styles text for Note and Text, cleaning it first. It is for moments and names of settings.
func (o *Output) Accent(s string) any { return o.style("1;95", s) }

// Dim is for what matters less, such as times.
func (o *Output) Dim(s string) any { return o.style("90", s) }

// Good is for what went right.
func (o *Output) Good(s string) any { return o.style("1;92", s) }

// Bad is for what went wrong.
func (o *Output) Bad(s string) any { return o.style("1;91", s) }

func (o *Output) style(code, s string) any {
	if !o.Color {
		return s
	}
	return styled("\x1b[" + code + "m" + Clean(s) + "\x1b[0m")
}

// Clean makes s safe to print on a terminal, on one line: control characters, the escape that starts
// terminal sequences among them, and the characters that reorder text are dropped, and line breaks and
// tabs become spaces.
func Clean(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t' || r == '\u2028' || r == '\u2029':
			return ' '
		case unsafe(r):
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "\ufffd"))
}

func unsafe(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)
}

// escapeJSON writes the characters Clean drops as JSON escapes, which leaves the values as they were.
// JSON already escapes the C0 controls.
func escapeJSON(s string) string {
	if strings.IndexFunc(s, unsafe) < 0 && utf8.ValidString(s) {
		return s
	}
	var b strings.Builder
	for _, r := range strings.ToValidUTF8(s, "\ufffd") {
		if unsafe(r) {
			_, _ = fmt.Fprintf(&b, `\u%04x`, r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
