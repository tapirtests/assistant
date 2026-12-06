package generation

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tapirtests/core/model"
)

func TestMaskProjectPreservesContractsAndReferences(t *testing.T) {
	project := &model.Project{
		Env: []model.EnvVarDecl{{Name: "AUTH_VALUE", Secret: true}},
		SecuritySchemes: map[string]*model.SecurityScheme{
			"vendor": {In: model.InHeader, ParamName: "X-Knock"},
		},
	}
	raw := []byte(`{
		"baseUrl":"https://example.test",
		"description":"Examples: signed-example, knock-example, param-example and secret-default.",
		"requests":{"list":{"inputs":[
			{"name":"auth.bearer","schema":{"type":"string","example":"signed-example"}},
			{"name":"header.X-Knock","schema":{"type":"object","properties":{"id":{"type":"string","examples":["knock-example"]}}}},
			{"name":"query.password","schema":{"type":"integer","default":975531}},
			{"name":"query.room","schema":{"type":"string","example":"101"}}
		]}},
		"scenarios":{"probe":{"inputs":[{"name":"AUTH_VALUE","default":"secret-default"}],"steps":[
			{"inputs":{"header.X-Knock":"param-example","auth.bearer":"{{env.AUTH_VALUE}}"}}
		]}},
		"root":{"vars":{"AUTH_VALUE":"{{env.AUTH_VALUE}}"}}
	}`)
	mask, data, err := maskProject(raw, project)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"signed-example", "knock-example", "param-example", "secret-default", "975531", "https://example.test"} {
		if strings.Contains(string(data), value) {
			t.Errorf("provider payload exposed %q", value)
		}
	}
	for _, value := range []string{`"type":"string"`, `"type":"integer"`, `"name":"auth.bearer"`, `"name":"header.X-Knock"`, `"example":"101"`, "{{env.AUTH_VALUE}}"} {
		if !strings.Contains(string(data), value) {
			t.Errorf("provider payload lost %q", value)
		}
	}
	retry := mask.redactJSON([]byte(`{"diagnostic":"param-example and {{env.AUTH_VALUE}}","token":"only-in-retry"}`))
	if !json.Valid(retry) || strings.Contains(string(retry), "param-example") || strings.Contains(string(retry), "only-in-retry") || !strings.Contains(string(retry), "{{env.AUTH_VALUE}}") {
		t.Errorf("unexpected retry context %s", retry)
	}
}

func TestMaskFreeTextCredentialsAndURLUserInfo(t *testing.T) {
	raw := []byte(`{"baseUrl":"https://demo:password-in-url@example.test","description":"The URL password appears here: password-in-url"}`)
	mask, data, err := maskProject(raw, &model.Project{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "password-in-url") {
		t.Errorf("provider payload exposed URL password")
	}
	message := "Use https://demo:chat-password@example.test/?api_key=key-in-url, password: chat-secret, Authorization: Bearer abc.xyz or https://{{env.USER}}:templated-password@example.test and {{env.DEMO_TOKEN}}"
	redacted := mask.redact(message)
	for _, secret := range []string{"chat-password", "key-in-url", "chat-secret", "abc.xyz", "templated-password"} {
		if strings.Contains(redacted, secret) {
			t.Errorf("free text exposed %q", secret)
		}
	}
	for _, keep := range []string{"example.test", "{{env.DEMO_TOKEN}}", "{{env.USER}}"} {
		if !strings.Contains(redacted, keep) {
			t.Errorf("free text lost %q", keep)
		}
	}
}
