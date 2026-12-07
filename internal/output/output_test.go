package output

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
)

const hostile = "a\x1b]0;owned\x07\x1b[2Jb\u009b31mc\u202ed\r\ne\x7f\xff"

func TestTextIsCleaned(t *testing.T) {
	var results, notes bytes.Buffer
	o := New(&results, &notes)
	o.Color = true

	o.Text("%s %-4s|", hostile, "x")
	o.Text("%s", o.Good(hostile))
	o.Note("failed:\n%v", errors.New(hostile))

	const clean = "a]0;owned[2Jb31mcd e\ufffd"
	if want := clean + " x   |\n\x1b[1;92m" + clean + "\x1b[0m\n"; results.String() != want {
		t.Errorf("got %q, want %q", results.String(), want)
	}
	if want := "failed:\n" + clean + "\n"; notes.String() != want {
		t.Errorf("got %q, want %q", notes.String(), want)
	}
}

func TestJSONKeepsItsValuesWithoutControlCharacters(t *testing.T) {
	var results bytes.Buffer
	raw := json.RawMessage("{\n \"text\": \"b\u009b31m\u202e\",\n \"big\": 12345678901234567890}")

	if err := New(&results, nil).Raw(raw); err != nil {
		t.Fatal(err)
	}

	if want := `{"text":"b\u009b31m\u202e","big":12345678901234567890}` + "\n"; results.String() != want {
		t.Errorf("got %s, want %s", results.String(), want)
	}
}
