package sample

import (
	"maps"
	"slices"
	"testing"

	"github.com/sparklecomputer/sparkle-cli/internal/apitest"
)

func TestSamplesMatchTheSpec(t *testing.T) {
	spec, err := apitest.LoadSpec()
	if err != nil {
		t.Fatal(err)
	}
	schemas := spec.EventSchemas()
	if got, want := Types(), slices.Sorted(maps.Keys(schemas)); !slices.Equal(got, want) {
		t.Errorf("there are samples of %v, and the API sends %v", got, want)
	}
	for _, eventType := range Types() {
		event, err := Event(eventType)
		if err != nil {
			t.Fatal(err)
		}
		if err := spec.Validate(schemas[eventType], event.Raw); err != nil {
			t.Errorf("%s: %v", eventType, err)
		}
		if again, err := Event(eventType); err != nil || again.ID == event.ID {
			t.Errorf("%s: a second one has the same ID, %v", eventType, err)
		}
	}
}
