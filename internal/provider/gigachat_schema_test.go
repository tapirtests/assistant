package provider

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestGigaChatResponseFormat(t *testing.T) {
	var format map[string]any
	if err := json.Unmarshal(gigaChatResponseFormat, &format); err != nil {
		t.Fatal(err)
	}
	if format["type"] != "json_schema" {
		t.Fatalf("unexpected format type %q", format["type"])
	}
	schema := schemaObject(t, format, "schema")
	if !reflect.DeepEqual(schema["required"], []any{"mode", "cases"}) {
		t.Fatalf("cases may be empty for rule changes, requestId stays optional, got %v", schema["required"])
	}
	root := schemaObject(t, schema, "properties")
	cases := schemaObject(t, root, "cases")
	proposal := schemaObject(t, cases, "items")
	if !reflect.DeepEqual(proposal["required"], []any{"case", "action", "expectations"}) {
		t.Fatalf("all actions share case, action and expectations, got %v", proposal["required"])
	}
	fields := schemaObject(t, proposal, "properties")
	evidence := schemaObject(t, schemaObject(t, fields, "expectations"), "items")
	if !reflect.DeepEqual(evidence["required"], []any{"stepId", "expectIndex", "kind", "description"}) {
		t.Fatalf("ruleId should only be supplied for rule evidence, got %v", evidence["required"])
	}
	proof := schemaObject(t, schemaObject(t, fields, "reuseProof"), "properties")
	proofStep := schemaObject(t, schemaObject(t, proof, "steps"), "items")
	if !reflect.DeepEqual(proofStep["required"], []any{"stepId", "requestId", "expect"}) {
		t.Fatalf("unexpected reuse step shape %v", proofStep)
	}
	assertion := schemaObject(t, schemaObject(t, schemaObject(t, proofStep, "properties"), "expect"), "items")
	value := schemaObject(t, schemaObject(t, assertion, "properties"), "value")
	if len(value) != 0 || !reflect.DeepEqual(assertion["required"], []any{"path", "op"}) {
		t.Fatalf("assertion values should be arbitrary JSON and optional for presence checks, got %v", assertion)
	}
	if _, err := json.Marshal(format); err != nil {
		t.Fatalf("response format must be JSON serializable: %v", err)
	}
}

func schemaObject(t *testing.T, object map[string]any, key string) map[string]any {
	t.Helper()
	child, ok := object[key].(map[string]any)
	if !ok {
		t.Fatalf("expected schema object at %q, got %v", key, object[key])
	}
	return child
}
