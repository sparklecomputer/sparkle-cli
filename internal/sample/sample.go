// Package sample holds an example of each event Sparkle sends. The tests check them against the API's
// OpenAPI spec.
package sample

import (
	"crypto/rand"
	"embed"
	"encoding/json"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/sparklecomputer/sparkle-go/sparkle"
)

//go:embed events/*.json
var events embed.FS

// Types lists the event types there is a sample of, sorted.
func Types() []string {
	files, err := fs.Glob(events, "events/*.json")
	if err != nil {
		panic(err)
	}
	for i, file := range files {
		files[i] = strings.TrimSuffix(strings.TrimPrefix(file, "events/"), ".json")
	}
	slices.Sort(files)
	return files
}

// Event returns the sample of a type in [Types], happening now under an ID of its own, so that a
// handler that drops repeats takes every one.
func Event(eventType string) (*sparkle.Event, error) {
	b, err := events.ReadFile("events/" + eventType + ".json")
	if err != nil {
		return nil, err
	}
	var envelope struct {
		ID        string          `json:"id"`
		Object    string          `json:"object"`
		Type      string          `json:"type"`
		Livemode  bool            `json:"livemode"`
		CreatedAt time.Time       `json:"created_at"`
		Data      json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(b, &envelope); err != nil {
		return nil, err
	}
	envelope.ID = "evt_cli" + strings.ToLower(rand.Text()[:17])
	envelope.CreatedAt = time.Now().UTC().Truncate(time.Second)
	body, err := json.Marshal(envelope)
	if err != nil {
		return nil, err
	}
	event := &sparkle.Event{}
	return event, json.Unmarshal(body, event)
}
