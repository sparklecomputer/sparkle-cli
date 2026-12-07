package transcript

import (
	"slices"
	"testing"
)

// Every transcript below is made up, in the shape a tool writes.
func TestRead(t *testing.T) {
	const vtt = "WEBVTT\r\n\r\n1\r\n00:00:01.000 --> 00:00:03.500\r\nAna Lima: Could you send the notes to the team?\r\n\r\n" +
		"2\r\n00:00:03.600 --> 00:00:05.000\r\nand the deck.\r\n\r\n3\r\n00:00:05.100 --> 00:00:06.000\r\n<v Bo Chen>Sure.</v>\r\n"
	tests := []struct {
		name  string
		body  string
		title string
		want  []Line
	}{
		{
			name: "sparkle turns", title: "Renewal call",
			body: `{"title": "Renewal call", "turns": [
				{"id": "t1", "final": true, "speaker": "ana", "name": "Ana Lima", "channel": "mic", "start": 0.5, "end": 2.0,
				 "text": "We'll go with the annual plan."},
				{"id": "t2", "final": false, "speaker": "bo", "channel": "remote", "start": 2.1, "end": 3.0, "text": "Could you"}]}`,
			want: []Line{
				{ID: "t1", Final: true, Speaker: "ana", Name: "Ana Lima", Channel: "mic", Start: 0.5, End: 2, Text: "We'll go with the annual plan."},
				{ID: "t2", Speaker: "bo", Channel: "remote", Start: 2.1, End: 3, Text: "Could you"},
			},
		},
		{
			name: "utterances in milliseconds",
			body: `{"id": "5551722", "utterances": [
				{"speaker": "A", "text": "Could you send the notes to the team?", "start_ms": 1200, "end_ms": 3400},
				{"speaker": "B", "text": "Sure, today.", "start_ms": 3500, "end_ms": 4100}]}`,
			want: []Line{
				{Final: true, Speaker: "A", Name: "A", Start: 1.2, End: 3.4, Text: "Could you send the notes to the team?"},
				{Final: true, Speaker: "B", Name: "B", Start: 3.5, End: 4.1, Text: "Sure, today."},
			},
		},
		{
			name: "nested utterances with numbered speakers",
			body: `{"results": {"utterances": [
				{"speaker": 0, "transcript": "Let's ship on Friday.", "start": 0.0, "end": 1.6},
				{"speaker": 1, "transcript": "Agreed.", "start": 1.8, "end": 2.2}]}}`,
			want: []Line{
				{Final: true, Speaker: "0", Name: "Speaker 0", End: 1.6, Text: "Let's ship on Friday."},
				{Final: true, Speaker: "1", Name: "Speaker 1", Start: 1.8, End: 2.2, Text: "Agreed."},
			},
		},
		{
			name: "array with clock times",
			body: `[{"speaker_name": "Ana Lima", "text": "Who owns the migration?", "start_time": "00:00:05.000", "end_time": "00:00:07.500"},
				{"name": "Bo Chen", "text": "I do.", "start_time": "00:00:08"}]`,
			want: []Line{
				{Final: true, Speaker: "ana-lima", Name: "Ana Lima", Start: 5, End: 7.5, Text: "Who owns the migration?"},
				{Final: true, Speaker: "bo-chen", Name: "Bo Chen", Start: 8, End: 8.8, Text: "I do."},
			},
		},
		{
			name: "transcript text in a field",
			body: `{"transcript": "Ana Lima: Can someone check the invoice?\nBo Chen: On it."}`,
			want: []Line{
				{Final: true, Speaker: "ana-lima", Name: "Ana Lima", End: 2, Text: "Can someone check the invoice?"},
				{Final: true, Speaker: "bo-chen", Name: "Bo Chen", Start: 2, End: 2.8, Text: "On it."},
			},
		},
		{
			name: "vtt", body: vtt,
			want: []Line{
				{Final: true, Speaker: "ana-lima", Name: "Ana Lima", Start: 1, End: 3.5, Text: "Could you send the notes to the team?"},
				{Final: true, Speaker: "ana-lima", Name: "Ana Lima", Start: 3.6, End: 5, Text: "and the deck."},
				{Final: true, Speaker: "bo-chen", Name: "Bo Chen", Start: 5.1, End: 6, Text: "Sure."},
			},
		},
		{
			name: "srt after a byte order mark",
			body: "\xef\xbb\xbf1\n00:00:01,000 --> 00:00:03,500\nAna Lima: Could you send the notes?\n\n2\n00:00:04,000 --> 00:00:05,000\nBo Chen: Sure.\n",
			want: []Line{
				{Final: true, Speaker: "ana-lima", Name: "Ana Lima", Start: 1, End: 3.5, Text: "Could you send the notes?"},
				{Final: true, Speaker: "bo-chen", Name: "Bo Chen", Start: 4, End: 5, Text: "Sure."},
			},
		},
		{
			name: "plain text with a continuation and a stamp",
			body: "Ana Lima: Could you send the notes to the team?\nthe ones from Monday.\n[0:10] Bo Chen: Sure.\n",
			want: []Line{
				{Final: true, Speaker: "ana-lima", Name: "Ana Lima", End: 4.8, Text: "Could you send the notes to the team? the ones from Monday."},
				{Final: true, Speaker: "bo-chen", Name: "Bo Chen", Start: 10, End: 10.4, Text: "Sure."},
			},
		},
		{
			name: "text that opens with a stamp is not JSON",
			body: "[0:01] Ana Lima: Ready?\n[0:03] Bo Chen: Ready.\n",
			want: []Line{
				{Final: true, Speaker: "ana-lima", Name: "Ana Lima", Start: 1, End: 1.4, Text: "Ready?"},
				{Final: true, Speaker: "bo-chen", Name: "Bo Chen", Start: 3, End: 3.4, Text: "Ready."},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Read([]byte(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got.Lines, tt.want) || got.Title != tt.title {
				t.Errorf("got %q\n%+v\nwant %q\n%+v", got.Title, got.Lines, tt.title, tt.want)
			}
		})
	}
}

func TestReadRefusesWhatItCannotRead(t *testing.T) {
	for name, body := range map[string]string{
		"empty":                   "  \n",
		"json without utterances": `{"event": "meeting.ended", "payload": {"topic": "Weekly"}}`,
		"json of other things":    `[{"id": 1}, {"id": 2}]`,
		"broken json":             `{"turns": [`,
		"text without speakers":   "Notes from today.\nShip on Friday.\n",
		"vtt without cues":        "WEBVTT\n\nNOTE nothing here\n",
	} {
		if got, err := Read([]byte(body)); err == nil {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}
