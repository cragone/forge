package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// TestPayloadShapeMatchesSchemas checks each event payload type against its
// documented schema: every required key is present, and no key is outside the
// schema's properties. Field names and nesting are what consumers depend on.
// (No JSON Schema validator is used; the schemas are checked structurally.)
func TestPayloadShapeMatchesSchemas(t *testing.T) {
	cases := map[string]any{
		"push.schema.json":          pushData{},
		"ref-change.schema.json":    refChangeData{},
		"branch-merged.schema.json": branchMergedData{},
		"repo-event.schema.json":    repoEventData{},
		"member.schema.json":        memberEventData{},
		"secret-event.schema.json":  secretEventData{},
		"pull-request.schema.json":  pullEventData{},
		"issue.schema.json":         issueEventData{},
		"status.schema.json":        statusEventData{},
		"card.schema.json":          cardEventData{},
		"envelope.schema.json":      eventEnvelope{},
	}
	for file, v := range cases {
		raw, err := os.ReadFile(filepath.Join("docs", "webhooks", "schemas", file))
		if err != nil {
			t.Fatal(err)
		}
		var sch struct {
			Required   []string                   `json:"required"`
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(raw, &sch); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		var keys []string
		for k := range got {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if _, ok := sch.Properties[k]; !ok {
				t.Errorf("%s: payload key %q is not in the schema", file, k)
			}
		}
		for _, r := range sch.Required {
			if _, ok := got[r]; !ok {
				t.Errorf("%s: required key %q missing from payload", file, r)
			}
		}
	}
}
