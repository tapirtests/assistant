package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func testClient(t *testing.T, transport testTransport) *Client {
	t.Helper()
	client, err := New("http://127.0.0.1:8000/v1/", "fixture-model", "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	client.http.Transport = transport
	return client
}

func providerResponse(status int, content string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(content))}
}

var prompt = []byte(`{"instructions":"Provide one JSON object.","message":"Can you check this?"}`)

func TestClientRetriesUnavailableUpstreamAndKeepsCredentialsInHeader(t *testing.T) {
	calls := 0
	client := testClient(t, func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != "POST" || req.URL.String() != "http://127.0.0.1:8000/v1/chat/completions" ||
			req.Header.Get("Authorization") != "Bearer fixture-key" ||
			req.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
		}
		defer req.Body.Close()
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "fixture-key") {
			t.Fatal("credential was copied into the provider prompt")
		}
		var payload struct {
			Model          string
			Temperature    int
			MaxTokens      int               `json:"max_tokens"`
			ResponseFormat map[string]string `json:"response_format"`
			Messages       []message
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Model != "fixture-model" || payload.Temperature != Temperature || payload.MaxTokens != MaxTokens ||
			payload.ResponseFormat["type"] != "json_object" || len(payload.Messages) != 2 ||
			payload.Messages[0] != (message{Role: "system", Content: "Provide one JSON object."}) ||
			payload.Messages[1] != (message{Role: "user", Content: `{"message":"Can you check this?"}`}) {
			t.Fatalf("unexpected provider payload: %s", raw)
		}
		if calls == 1 {
			return providerResponse(503, "upstream unavailable"), nil
		}
		return providerResponse(200, `{"choices":[{"message":{"content":"{}"},"finish_reason":"stop"}]}`), nil
	})
	data, err := client.Complete(context.Background(), prompt)
	if err != nil || string(data) != "{}" || calls != 2 {
		t.Fatalf("Complete got %q, err=%v, calls=%d", data, err, calls)
	}
}

func TestClientDoesNotFollowRedirectOrRetryUnauthorized(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		err    string
	}{
		{name: "redirect", status: 307, err: "HTTP 307"},
		{name: "unauthorized", status: 401, err: "HTTP 401"},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			client := testClient(t, func(req *http.Request) (*http.Response, error) {
				defer req.Body.Close()
				calls++
				if req.URL.Host != "127.0.0.1:8000" {
					t.Fatalf("provider followed redirect to %s", req.URL.Host)
				}
				res := providerResponse(test.status, "fixture-key")
				res.Header = http.Header{"Location": {"http://127.0.0.1:8001/redirect"}}
				return res, nil
			})
			_, err := client.Complete(context.Background(), prompt)
			if err == nil || !strings.Contains(err.Error(), test.err) ||
				strings.Contains(err.Error(), "fixture-key") || calls != 1 {
				t.Fatalf("Complete got err=%v, calls=%d", err, calls)
			}
		})
	}
}

func TestClientTimeoutCancelsTransport(t *testing.T) {
	calls := 0
	client := testClient(t, func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		calls++
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	client.http.Timeout = 15 * time.Millisecond
	_, err := client.Complete(context.Background(), prompt)
	if !errors.Is(err, context.DeadlineExceeded) || calls != 1 {
		t.Fatalf("Complete got err=%v, calls=%d", err, calls)
	}
}

func TestNewRejectsUnsafeEndpoint(t *testing.T) {
	for _, input := range []string{
		"http://example.invalid/v1",
		"https://username:password@example.invalid/v1",
		"https://example.invalid/v1?token=key",
		"https://example.invalid/v1#fragment",
	} {
		if _, err := New(input, "fixture-model", ""); err == nil {
			t.Errorf("accepted invalid endpoint: %s", input)
		}
	}
}

func TestClientRejectsTruncatedCompletion(t *testing.T) {
	client := testClient(t, func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		return providerResponse(200, `{"choices":[{"message":{"content":"{}"},"finish_reason":"length"}]}`), nil
	})
	data, err := client.Complete(context.Background(), prompt)
	if err == nil || !strings.Contains(err.Error(), "token limit") || len(data) != 0 {
		t.Fatalf("Complete returned %q, err=%v", data, err)
	}
}

func TestRateLimitHonorsRetryAfterAndMeasuresUsage(t *testing.T) {
	calls := 0
	c := testClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			res := providerResponse(429, "busy")
			res.Header = http.Header{"Retry-After": {"0"}}
			return res, nil
		}
		return providerResponse(200, `{"usage":{"prompt_tokens":12,"completion_tokens":4},"choices":[{"message":{"content":"{}"}}]}`), nil
	})
	ctx, usage := Measure(t.Context())
	_, err := c.Complete(ctx, prompt)
	if err != nil || calls != 2 || *usage != (Usage{12, 4}) {
		t.Fatalf("calls=%d usage=%v err=%v", calls, usage, err)
	}
	c = testClient(t, func(r *http.Request) (*http.Response, error) {
		res := providerResponse(429, "busy")
		res.Header = http.Header{"Retry-After": {"120"}}
		return res, nil
	})
	_, err = c.Complete(ctx, prompt)
	var limited *RateLimitError
	if !errors.As(err, &limited) || limited.After != 2*time.Minute {
		t.Fatal(err)
	}
}
