package generation

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func TestPreserveLayoutAddsNestedScenarioAndLinks(t *testing.T) {
	original := []byte("{\n\t\"version\" : 1,\n\t\"root\": {\n\t\t\"scenarios\": [\n\t\t\t{ \"scenarioId\": \"existing\" }\n\t\t]\n\t},\n\t\"scenarios\": {\n\t\t\"existing\" : { \"z\": \"<\", \"a\": 2 }\n\t}\n}\n")
	candidate := []byte(`{"root":{"scenarios":[{"scenarioId":"existing"},{"scenarioId":"new"}]},"scenarios":{"existing":{"a":2,"z":"\u003c"},"new":{"name":"New case"}},"version":1}`)
	expected := []byte("{\n\t\"version\" : 1,\n\t\"root\": {\n\t\t\"scenarios\": [\n\t\t\t{ \"scenarioId\": \"existing\" },\n\t\t\t{\n\t\t\t\t\"scenarioId\": \"new\"\n\t\t\t}\n\t\t]\n\t},\n\t\"scenarios\": {\n\t\t\"existing\" : { \"z\": \"<\", \"a\": 2 },\n\t\t\"new\": {\n\t\t\t\"name\": \"New case\"\n\t\t}\n\t}\n}\n")
	verifyLayout(t, original, candidate, expected)
}

func TestPreserveLayoutUpdatesCompactRule(t *testing.T) {
	original := []byte(` {"version":1, "rules":[{"id":"a", "description" : "old", "requestIds":["x","y"]}, {"id":"b"}], "bindings":[]} `)
	candidate := []byte(`{"rules":[{"id":"a","description":"new","requestIds":["x"]},{"id":"b"}],"version":1,"bindings":[{"ruleId":"a"}]}`)
	expected := []byte(` {"version":1, "rules":[{"id":"a", "description" : "new", "requestIds":["x"]}, {"id":"b"}], "bindings":[{"ruleId":"a"}]} `)
	verifyLayout(t, original, candidate, expected)
}

func TestPreserveLayoutAddsToEmptyContainers(t *testing.T) {
	original := []byte("{\n  \"rules\": [\n  ],\n  \"bindings\": []\n}\n")
	candidate := []byte(`{"version":1, "rules":[{"id":"a"}], "bindings":[]}`)
	expected := []byte("{\n  \"rules\": [\n    {\n      \"id\": \"a\"\n    }\n  ],\n  \"bindings\": [],\n  \"version\": 1\n}\n")
	verifyLayout(t, original, candidate, expected)
}

func verifyLayout(t *testing.T, original, candidate, expected []byte) {
	t.Helper()
	got, err := preserveLayout(original, candidate)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, expected) {
		t.Fatalf("got %q, want %q", got, expected)
	}
	var result, wanted any
	if err := json.Unmarshal(got, &result); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(candidate, &wanted); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result, wanted) {
		t.Fatalf("JSON differs from candidate: %v vs %v", result, wanted)
	}
}
