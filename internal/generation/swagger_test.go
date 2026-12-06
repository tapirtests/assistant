package generation

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tapirtests/core/format"
	"github.com/tapirtests/core/model"
)

const sampleSwagger = `{
  "swagger": "2.0",
  "security": [{"api":[]}, {}],
  "securityDefinitions": {
    "api":{"type":"apiKey","in":"header","name":"X-API-Key"},
    "unrelated":{"type":"basic"}
  },
  "paths": {
    "/objects/{id}": {
      "parameters": [{"$ref":"#/parameters/ID"}, {"name":"q","in":"query","type":"string","maxLength":5}],
      "post": {
        "operationId":"createObject",
        "summary":"Create an object",
        "consumes":["application/json"],
        "parameters": [
          {"name":"q","in":"query","type":"string","maxLength":42},
          {"name":"payload","in":"body","required":true,"schema":{"$ref":"#/definitions/Object"}}
        ],
        "responses":{"201":{"$ref":"#/responses/Created"}}
      }
    },
    "/unrelated": {"get":{"operationId":"unrelated","responses":{"200":{"description":"OK"}}}}
  },
  "parameters": {"ID":{"name":"id","in":"path","required":true,"type":"integer"}},
  "responses": {"Created":{"description":"Object created","schema":{"$ref":"#/definitions/Object"}}},
  "definitions": {"Object":{"type":"object","properties":{"name":{"type":"string"}}}}
}`

const swaggerProject = `{
  "formatVersion": "1",
  "name": "Example",
  "baseUrl": "https://example.test",
  "spec": {"type":"swagger2", "source":"spec.json", "hash":"sha256:example"},
  "root": {"name":"root"}
}`

const useImportedRequest = `{
  "mode":"single","requestId":"createObject","cases":[{
    "case":"Creates the object","action":"add","scenarioId":"createOnce",
    "scenario":{"steps":[{"id":"create","type":"request","requestId":"createObject",
      "inputs":{"path.id":42,"body":{"name":"Example"}},"expect":[{"path":"$.status","op":"equals","value":201}]}]},
    "expectations":[{"stepId":"create","expectIndex":0,"kind":"contract","description":"The operation documents 201 on creation."}]
  }]
}`

func TestGenerateImportsSelectedSwaggerOperation(t *testing.T) {
	base := Pair{Project: []byte(swaggerProject)}
	a := &stubAdapter{replies: []string{useImportedRequest}}
	result, err := Generate(t.Context(), a, base, Input{Message: "Check POST /objects/{id}", Swagger: []byte(sampleSwagger)})
	if err != nil || result.Candidate == nil {
		t.Fatalf("expected candidate with Swagger operation, got %#v, %v", result, err)
	}
	project, diagnostics := format.Decode(result.Candidate.Project, "tapir.json")
	if diagnostics.HasErrors() {
		t.Fatal(diagnostics)
	}
	if len(project.Requests) != 1 || len(project.SecuritySchemes) != 1 || project.SecuritySchemes["api"].ParamName != "X-API-Key" {
		t.Fatalf("unexpected imported definitions: %#v %#v", project.Requests, project.SecuritySchemes)
	}
	req := project.Requests["createObject"]
	decoded, ok := req.Operation.(model.HTTPOperation)
	if !ok || decoded.Method != "POST" || decoded.Path != "/objects/{id}" || decoded.Consumes != "application/json" {
		t.Fatalf("unexpected imported operation %#v", req.Operation)
	}
	inputs := map[string]model.InputField{}
	for _, input := range req.Inputs {
		inputs[input.Name] = input
	}
	if len(inputs) != 4 || !inputs["body"].Required || !inputs["path.id"].Required || inputs["auth.api"].Required {
		t.Fatalf("unexpected imported inputs %#v", inputs)
	}
	if !bytes.Contains(inputs["query.q"].Schema, []byte(`"maxLength": 42`)) ||
		!bytes.Contains(req.Responses["201"].Schema, []byte(`"name"`)) ||
		bytes.Contains(result.Candidate.Project, []byte(`"$ref"`)) {
		t.Errorf("parameter override or local schema resolution missing:\n%s", result.Candidate.Project)
	}
	if !bytes.Contains(result.Candidate.Project, []byte(`"spec": {"type":"swagger2", "source":"spec.json", "hash":"sha256:example"}`)) {
		t.Errorf("candidate modified original specification metadata:\n%s", result.Candidate.Project)
	}
}

func TestGenerateClarifiesUnsupportedSwaggerOperation(t *testing.T) {
	base := Pair{Project: []byte(swaggerProject)}
	for _, spec := range []string{
		strings.Replace(sampleSwagger, `"type":"apiKey"`, `"type":"basic"`, 1),
		strings.Replace(sampleSwagger, `#/parameters/ID`, `https://outside.test/ids.json`, 1),
		strings.Replace(sampleSwagger, `"operationId":"unrelated"`, `"operationId":"createObject"`, 1),
	} {
		a := &stubAdapter{}
		result, err := Generate(t.Context(), a, base, Input{Message: "Check POST /objects/{id}", Swagger: []byte(spec)})
		if err != nil || result.Candidate != nil || len(a.requests) != 0 || result.Cases[0].Action != "clarify" {
			t.Fatalf("unsupported import should request clarification, got %#v, %v", result, err)
		}
	}
}

func TestGenerateDiscardsImportForRuleOnlyEdit(t *testing.T) {
	a := &stubAdapter{replies: []string{`{"mode":"rules","ruleChange":{"action":"add","rule":{
		"id":"OBJECT-1","description":"Requires a known object name","requestIds":["createObject"],"source":"user"
	}}}`, `{"mode":"single","requestId":"createObject","cases":[{"case":"Creation","action":"clarify","question":"Which object name?"}]}`}}
	result, err := Generate(t.Context(), a, Pair{Project: []byte(swaggerProject)}, Input{Message: "Check createObject", RequestID: "createObject", Swagger: []byte(sampleSwagger)})
	if err != nil || result.Candidate != nil || len(result.Diagnostics) != 1 {
		t.Fatalf("rule edit must not cause import, got %#v, %v", result, err)
	}
}

func TestReadSwaggerConfinesSourceToProject(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "spec.json"), []byte(sampleSwagger), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := ReadSwagger(dir, []byte(swaggerProject))
	if err != nil || string(data) != sampleSwagger {
		t.Fatalf("expected project spec, got %v", err)
	}
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte(sampleSwagger), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "outside")); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"https://example.test/swagger.json", outside, "../outside.json", "outside", "."} {
		encoded, err := json.Marshal(source)
		if err != nil {
			t.Fatal(err)
		}
		project := strings.Replace(swaggerProject, `"spec.json"`, string(encoded), 1)
		if data, err := ReadSwagger(dir, []byte(project)); err == nil || data != nil {
			t.Errorf("unsafe source %q was read", source)
		}
	}
}
