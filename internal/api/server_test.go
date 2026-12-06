package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tapirtests/assistant/internal/workspace"
)

type testAdapter func(context.Context, []byte) ([]byte, error)

func (f testAdapter) Complete(ctx context.Context, payload []byte) ([]byte, error) {
	return f(ctx, payload)
}

func roomsStore(t *testing.T) (*workspace.Store, string, string, []byte) {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"tapir.json", "tapir.rules.json"} {
		raw, err := os.ReadFile(filepath.Join("../../examples/rooms", name))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(dir, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := workspace.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	return store, dir, workspace.Revision(pair), pair.Rules
}

func apiJSON(t *testing.T, handler http.Handler, method, path string, body any, status int, out any) {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(method, "http://127.0.0.1:8090"+path, bytes.NewReader(data))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s returned HTTP %d, want %d: %s", method, path, w.Code, status, w.Body.String())
	}
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRuleProposalAndManualRollback(t *testing.T) {
	store, dir, base, originalRules := roomsStore(t)
	handler := New(store, testAdapter(func(_ context.Context, payload []byte) ([]byte, error) {
		var prompt struct{ Message string }
		if err := json.Unmarshal(payload, &prompt); err != nil {
			t.Fatal(err)
		}
		switch prompt.Message {
		case "Уточни правило ROOMS-1: отсутствующие номера возвращают пустой массив с HTTP 200":
			return []byte(`{"mode":"rules","ruleChange":{"action":"update","rule":{"id":"ROOMS-1","description":"No matching room returns HTTP 200 and an empty array.","requestIds":["listRooms"],"source":"user"}}}`), nil
		case "Покажи правило ROOMS-1":
			return []byte(`{"mode":"rules","cases":[{"case":"Rooms rule","action":"show","ruleId":"ROOMS-1"}]}`), nil
		default:
			t.Fatalf("unexpected prompt: %q", prompt.Message)
			return nil, nil
		}
	}))
	var project struct{ Revision string }
	apiJSON(t, handler, "GET", "/v1/project", nil, 200, &project)
	if project.Revision != base {
		t.Fatalf("revision = %s, want %s", project.Revision, base)
	}

	var proposal struct{ ProposalID, Diff string }
	apiJSON(t, handler, "POST", "/v1/chat", map[string]string{
		"baseRevision": base, "message": "Уточни правило ROOMS-1: отсутствующие номера возвращают пустой массив с HTTP 200",
	}, 200, &proposal)
	if proposal.ProposalID == "" || !strings.Contains(proposal.Diff, "tapir.rules.json") {
		t.Fatalf("missing rule edit proposal: %+v", proposal)
	}
	path := "/v1/proposals/" + proposal.ProposalID
	var versions struct {
		Base, Candidate struct {
			Revision string
			Project  json.RawMessage
		}
	}
	apiJSON(t, handler, "GET", path, nil, 200, &versions)
	if versions.Base.Revision != base || versions.Candidate.Revision == base ||
		!bytes.Equal(versions.Base.Project, versions.Candidate.Project) {
		t.Fatalf("unexpected snapshots: %+v", versions)
	}
	var applied struct{ Revision string }
	apiJSON(t, handler, "POST", path+"/apply", nil, 200, &applied)
	if applied.Revision != versions.Candidate.Revision {
		t.Fatalf("applied revision = %s, want %s", applied.Revision, versions.Candidate.Revision)
	}
	apiJSON(t, handler, "POST", path+"/apply", nil, 200, nil)
	apiJSON(t, handler, "POST", "/v1/chat", map[string]string{
		"baseRevision": base, "message": "Покажи правило ROOMS-1",
	}, 409, nil)
	var listing struct {
		ProposalID string
		Cases      []struct {
			Action string
			Rule   struct{ Description string }
		}
	}
	apiJSON(t, handler, "POST", "/v1/chat", map[string]string{
		"baseRevision": applied.Revision, "message": "Покажи правило ROOMS-1",
	}, 200, &listing)
	if listing.ProposalID != "" || len(listing.Cases) != 1 || listing.Cases[0].Action != "show" ||
		listing.Cases[0].Rule.Description != "No matching room returns HTTP 200 and an empty array." {
		t.Fatalf("listing did not show the applied rule: %+v", listing)
	}

	saved, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	previous := saved
	previous.Rules = originalRules
	if err := os.WriteFile(filepath.Join(dir, "tapir.rules.json"), originalRules, 0600); err != nil {
		t.Fatal(err)
	}
	apiJSON(t, handler, "POST", path+"/apply", nil, 409, nil)
	now, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(now, previous) {
		t.Fatal("reapply overwrote the hand-restored workspace")
	}
}

func TestConversationRecoversFromUnknownSelection(t *testing.T) {
	store, _, revision, _ := roomsStore(t)
	calls := 0
	handler := New(store, testAdapter(func(_ context.Context, payload []byte) ([]byte, error) {
		calls++
		var prompt struct {
			RequestID string
			History   []string
		}
		if err := json.Unmarshal(payload, &prompt); err != nil {
			t.Fatal(err)
		}
		if prompt.RequestID != "listRooms" || len(prompt.History) < 2 ||
			!strings.Contains(strings.Join(prompt.History, "\n"), "Explain the operation") {
			t.Fatalf("recovered conversation had unexpected context: %+v", prompt)
		}
		return []byte(`{"mode":"single","requestId":"listRooms","cases":[{"case":"Empty filter","action":"clarify","question":"What status should an empty filter return?"}]}`), nil
	}))
	var first struct {
		ConversationID string
		Generation     struct{ Attempts int }
	}
	apiJSON(t, handler, "POST", "/v1/chat", map[string]string{
		"baseRevision": revision, "message": "Explain the operation", "requestId": "unknownRoomRequest",
	}, 200, &first)
	if first.ConversationID == "" || first.Generation.Attempts != 0 || calls != 0 {
		t.Fatalf("unknown request did not result in a local clarification: %+v; calls=%d", first, calls)
	}
	var followup struct {
		RequestID  string
		Generation struct{ Attempts int }
	}
	apiJSON(t, handler, "POST", "/v1/chat", map[string]string{
		"baseRevision": revision, "message": "Use GET /rooms/", "conversationId": first.ConversationID,
	}, 200, &followup)
	if followup.RequestID != "listRooms" || followup.Generation.Attempts != 1 || calls != 1 {
		t.Fatalf("follow-up did not recover from the unknown selection: %+v; calls=%d", followup, calls)
	}
}

func TestRequestBoundary(t *testing.T) {
	store, _, _, _ := roomsStore(t)
	handler := New(store, nil)
	tests := []struct {
		name, host, origin, fetchSite, contentType, body string
		status                                           int
	}{
		{name: "nonloopback Host", host: "example.invalid", status: 403},
		{name: "different Origin", origin: "http://127.0.0.1:8700", status: 403},
		{name: "cross-site metadata", fetchSite: "cross-site", status: 403},
		{name: "unsupported media type", contentType: "text/plain", body: "{}", status: 415},
		{name: "multiple JSON documents", contentType: "application/json", body: "{} {}", status: 400},
		{name: "unknown JSON field", contentType: "application/json", body: `{"unexpected":42}`, status: 400},
		{name: "same Origin with JSON charset", origin: "http://127.0.0.1:8090", contentType: "application/json; charset=utf-8", body: "{}", status: 400},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "http://127.0.0.1:8090/v1/chat", strings.NewReader(test.body))
			if test.host != "" {
				r.Host = test.host
			}
			r.Header.Set("Origin", test.origin)
			r.Header.Set("Sec-Fetch-Site", test.fetchSite)
			r.Header.Set("Content-Type", test.contentType)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != test.status {
				t.Fatalf("status = %d, want %d: %s", w.Code, test.status, w.Body.String())
			}
		})
	}
}
