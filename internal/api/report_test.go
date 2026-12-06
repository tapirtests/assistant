package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tapirtests/assistant/internal/generation"
	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/report"
)

type reportTestTransport func(*http.Request) (*http.Response, error)

func (transport reportTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}

func TestTrialMasksCredentialsInPublicReport(t *testing.T) {
	const envSecret = "582731"
	const querySecret = "server-side-query-value"
	const pathSecret = "server-side-path-value"
	t.Setenv("TAPIR_TEST_REPORT_PIN", envSecret)
	transport := reportTestTransport(func(r *http.Request) (*http.Response, error) {
		if got := r.URL.Path; got != "/fixture/"+pathSecret {
			t.Errorf("path = %q", got)
		}
		if got := r.URL.Query().Get("access"); got != querySecret {
			t.Errorf("query access = %q", got)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+envSecret {
			t.Errorf("authorization = %q", got)
		}
		headers := make(http.Header)
		headers.Set("Content-Type", "application/json")
		headers.Set("Set-Cookie", "sid=session-key; HttpOnly")
		body := fmt.Sprintf(`{"price":1999,"ordinary":"preserved","token":"returned-token-value","pinCopy":%s,"opaque":"schema-secret-value","other":"%s"}`, envSecret, querySecret)
		return &http.Response{StatusCode: 200, Header: headers, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	project := fmt.Sprintf(`{
		"formatVersion":"1",
		"name":"report fixture",
		"baseUrl":%q,
		"env":[{"name":"TAPIR_TEST_REPORT_PIN","secret":true}],
		"requests":{
			"get":{
				"operation":{"protocol":"http","method":"GET","path":"/fixture/{ticket}"},
				"custom":true,
				"inputs":[
					{"name":"header.Authorization"},
					{"name":"path.ticket","required":true,"schema":{"type":"string","x-secret":true}},
					{"name":"query.access","schema":{"type":"string","writeOnly":true}}
				],
				"responses":{"200":{"schema":{"type":"object","properties":{"opaque":{"type":"string","format":"password"}}}}}
			}
		},
		"scenarios":{"probe":{"steps":[{
			"id":"read","type":"request","requestId":"get",
			"inputs":{"header.Authorization":"Bearer {{env.TAPIR_TEST_REPORT_PIN}}","query.access":%q,"path.ticket":%q},
			"extract":{"alias":"$.body.token"},
			"expect":[
				{"path":"$.body.price","op":"equals","value":1999},
				{"path":"$.body.token","op":"equals","value":"returned-token-value"}
			]
		}]}},
		"root":{"name":"root","main":{"scenarios":[{"scenarioId":"probe"}]}}
	}`, "https://fixture.invalid", querySecret, pathSecret)
	run, err := trialWithTransport(context.Background(), generation.Pair{Project: []byte(project)}, "/root", runOptions{ScenarioID: "probe"}, transport)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != report.Passed {
		t.Fatalf("unexpected status %q: %#v", run.Status, run)
	}
	data, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	public := string(data)
	for _, secret := range []string{envSecret, querySecret, pathSecret, "session-key", "returned-token-value", "schema-secret-value"} {
		if strings.Contains(public, secret) {
			t.Errorf("public report contains %q: %s", secret, public)
		}
	}
	for _, evidence := range []string{`"price":1999`, `"actual":1999`, `"ordinary":"preserved"`, `"alias":"[REDACTED]"`} {
		if !strings.Contains(public, evidence) {
			t.Errorf("public report lacks %s: %s", evidence, public)
		}
	}
}

func TestPublicReportMasksRunErrors(t *testing.T) {
	project := &model.Project{Env: []model.EnvVarDecl{{Name: "PRIVATE", Secret: true}}}
	run, err := publicReport(&report.Run{Error: "received Bearer returned-private"}, errors.New("request failed with declared-private"), project, map[string]string{"PRIVATE": "declared-private"})
	if run.Error != "received Bearer "+masked {
		t.Errorf("run error = %q", run.Error)
	}
	if err.Error() != "request failed with "+masked {
		t.Errorf("returned error = %v", err)
	}
}
