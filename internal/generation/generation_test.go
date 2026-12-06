package generation

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/tapirtests/core/format"
)

type stubAdapter struct {
	replies  []string
	requests [][]byte
}

func (a *stubAdapter) Complete(_ context.Context, payload []byte) ([]byte, error) {
	index := len(a.requests)
	a.requests = append(a.requests, payload)
	if index >= len(a.replies) {
		return nil, fmt.Errorf("unexpected model call %d", index+1)
	}
	return []byte(a.replies[index]), nil
}

func rooms(t *testing.T) Pair {
	t.Helper()
	project, err := os.ReadFile("../../examples/rooms/tapir.json")
	if err != nil {
		t.Fatal(err)
	}
	rules, err := os.ReadFile("../../examples/rooms/tapir.rules.json")
	if err != nil {
		t.Fatal(err)
	}
	return Pair{Project: project, Rules: rules}
}

const proofResponse = `{
	"mode":"single","requestId":"listRooms","cases":[{
		"case":"Return known room","action":"reuse","scenarioId":"listAvailableRooms",
		"reuseProof":{"callAlias":"listAvailableRooms","steps":[{
			"stepId":"listKnownRoom","requestId":"listRooms","inputs":{"query.number":"101"},
			"expect":[{"path":"$.status","op":"equals","value":200},{"path":"$.body[0].number","op":"equals","value":"101"}]
		}]}
	}]
}`

const addResponse = `{
	"mode":"single","requestId":"listRooms","cases":[{
		"case":"Missing room","action":"add","scenarioId":"checkMissingRoom",
		"scenario":{"steps":[{"id":"check","type":"request","requestId":"listRooms","inputs":{"query.number":"999999"},
			"expect":[{"path":"$.status","op":"equals","value":200},{"path":"$.body","op":"equals","value":[]}]
		}]},
		"expectations":[
			{"stepId":"check","expectIndex":0,"kind":"rule","ruleId":"ROOMS-1","description":"The rule requires status 200."},
			{"stepId":"check","expectIndex":1,"kind":"hypothesis","description":"The example hypothesizes an empty array."}
		]
	}]
}`

func TestGenerationRejectsFalseReuseAndAcceptsEvidence(t *testing.T) {
	falseProof := strings.Replace(proofResponse, `"path":"$.body[0].number","op":"equals","value":"101"`, `"path":"$.body","op":"equals","value":[]`, 1)
	wrongInput := strings.Replace(proofResponse, `"query.number":"101"`, `"query.number":"999999"`, 1)
	a := &stubAdapter{replies: []string{falseProof, wrongInput, proofResponse}}
	result, err := Generate(t.Context(), a, rooms(t), Input{Message: "Check returning a known room", RequestID: "listRooms", Group: "/root/rooms"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Diagnostics) != 2 || result.Candidate != nil || len(result.Cases) != 1 || result.Cases[0].Action != "reuse" {
		t.Fatalf("unexpected reuse result %#v", result)
	}
	for i, diagnostic := range []string{"does not match a required assertion", "does not match request or inputs"} {
		if !bytes.Contains(a.requests[i+1], []byte(diagnostic)) {
			t.Errorf("retry %d missing diagnostic %q", i+1, diagnostic)
		}
	}
}

func TestGenerationRetryPersistsHypothesisAndBindingFingerprint(t *testing.T) {
	base := rooms(t)
	invalid := strings.Replace(addResponse, "query.number", "query.invalid", 1)
	a := &stubAdapter{replies: []string{invalid, addResponse}}
	result, err := Generate(t.Context(), a, base, Input{Message: "Check missing room with list", RequestID: "listRooms", Group: "/root/rooms"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Candidate == nil || len(result.Diagnostics) != 1 || !bytes.Contains(a.requests[1], []byte("query.invalid")) || !bytes.Contains(a.requests[1], []byte("tapir.json")) {
		t.Fatalf("expected a validated candidate and core error feedback, got %#v", result)
	}
	project, diagnostics := format.Decode(result.Candidate.Project, "tapir.json")
	if diagnostics.HasErrors() {
		t.Fatal(diagnostics)
	}
	rules, err := readRules(result.Candidate.Rules, project)
	if err != nil || len(rules.Bindings) != 2 || rules.Bindings[1].Kind != "hypothesis" {
		t.Fatalf("missing persisted hypothesis or rule binding, got %#v, %v", rules, err)
	}

	edited := bytes.Replace(result.Candidate.Project, []byte(`"path": "$.body",
              "value": []`), []byte(`"path": "$.body",
              "value": [1]`), 1)
	if bytes.Equal(edited, result.Candidate.Project) {
		t.Fatal("test failed to edit the candidate's assertion value")
	}
	project, diagnostics = format.Decode(edited, "tapir.json")
	if diagnostics.HasErrors() {
		t.Fatal(diagnostics)
	}
	if _, err := readRules(result.Candidate.Rules, project); err == nil || !strings.Contains(err.Error(), "no longer matches") {
		t.Fatalf("changed assertion retained stale provenance, got %v", err)
	}
}

func TestGenerationReturnsDiagnosticWhenAttemptsExhausted(t *testing.T) {
	invalid := strings.Replace(addResponse, "query.number", "query.invalid", 1)
	a := &stubAdapter{replies: []string{invalid, invalid, invalid}}
	result, err := Generate(t.Context(), a, rooms(t), Input{Message: "Check missing room with list", RequestID: "listRooms", Group: "/root/rooms"})
	if err == nil || !strings.Contains(err.Error(), "query.invalid") || len(a.requests) != MaxAttempts || result.Candidate != nil {
		t.Fatalf("expected no candidate after %d attempts, got %#v, %v", MaxAttempts, result, err)
	}
}

func TestRuleCitationRequiresOneExactSource(t *testing.T) {
	rules := ruleFile{Rules: []Rule{{ID: "ROOMS-1"}, {ID: "ROOMS-10"}}}
	for description, want := range map[string]string{
		"Confirmed by ROOMS-10.":        "ROOMS-10",
		"ROOMS-1 and ROOMS-10 disagree": "",
		"There is a similar rule":       "",
		"ROOMS-100":                     "",
	} {
		if got := citedRule(description, rules); got != want {
			t.Errorf("%q: got %q, want %q", description, got, want)
		}
	}
}
