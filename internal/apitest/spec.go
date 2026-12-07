// Package apitest is a stand-in for Sparkle's API that refuses any request the API's OpenAPI spec
// doesn't allow. The tests use it, and `go run ./internal/apitest/serve` serves it to try the CLI
// offline.
package apitest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v3"
)

type object = map[string]any

// Spec is the API's OpenAPI document.
type Spec struct{ doc object }

// LoadSpec reads openapi.yaml, at the root of the repository.
func LoadSpec() (*Spec, error) {
	_, file, _, _ := runtime.Caller(0)
	b, err := os.ReadFile(filepath.Join(filepath.Dir(file), "../../openapi.yaml"))
	if err != nil {
		return nil, err
	}
	var parsed any
	if err := yaml.Unmarshal(b, &parsed); err != nil {
		return nil, err
	}
	// Through JSON, for the number types the validator expects.
	asJSON, err := json.Marshal(parsed)
	if err != nil {
		return nil, err
	}
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(string(asJSON)))
	if err != nil {
		return nil, err
	}
	return &Spec{doc.(object)}, nil
}

// EventSchemas are the schemas of the webhook events, by type.
func (s *Spec) EventSchemas() map[string]map[string]any {
	schemas := map[string]map[string]any{}
	for name, item := range s.doc["webhooks"].(object) {
		schemas[name] = jsonSchema(item.(object)["post"].(object)["requestBody"].(object))
	}
	return schemas
}

func jsonSchema(body object) object {
	return body["content"].(object)["application/json"].(object)["schema"].(object)
}

// Validate checks JSON against a schema of the document.
func (s *Spec) Validate(schema map[string]any, body []byte) error {
	value, err := jsonschema.UnmarshalJSON(strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.AssertFormat()
	if err := compiler.AddResource("schema.json", object{"components": s.doc["components"], "allOf": []any{schema}}); err != nil {
		return err
	}
	compiled, err := compiler.Compile("schema.json")
	if err != nil {
		return err
	}
	return compiled.Validate(value)
}

// CheckRequest reports how a request, whose path is under the API's base URL, breaks the spec.
func (s *Spec) CheckRequest(r *http.Request, path string, body []byte) error {
	var op object
	fewest := 0
	for template, item := range s.doc["paths"].(object) {
		candidate, ok := item.(object)[strings.ToLower(r.Method)].(object)
		if params := strings.Count(template, "{"); ok && matches(template, path) && (op == nil || params < fewest) {
			op, fewest = candidate, params
		}
	}
	if op == nil {
		return fmt.Errorf("the spec has no %s %s", r.Method, path)
	}

	query := r.URL.Query()
	parameters, _ := op["parameters"].([]any)
	for _, p := range parameters {
		param := p.(object)
		name := param["name"].(string)
		if param["in"] == "header" && param["required"] == true && r.Header.Get(name) == "" {
			return fmt.Errorf("no %s header", name)
		}
		query.Del(name)
	}
	if len(query) > 0 {
		return fmt.Errorf("query parameters the spec doesn't have: %v", query)
	}

	requestBody, ok := op["requestBody"].(object)
	if !ok {
		if len(body) > 0 {
			return errors.New("a body the operation doesn't take")
		}
		return nil
	}
	return s.Validate(jsonSchema(requestBody), body)
}

func matches(template, path string) bool {
	want, got := strings.Split(template, "/"), strings.Split(path, "/")
	if len(want) != len(got) {
		return false
	}
	for i := range want {
		if strings.HasPrefix(want[i], "{") && got[i] != "" {
			continue
		}
		if want[i] != got[i] {
			return false
		}
	}
	return true
}
