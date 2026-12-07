package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newTestGigaChat(t *testing.T) *Client {
	t.Helper()
	keyFile := filepath.Join(t.TempDir(), "auth-key")
	if err := os.WriteFile(keyFile, []byte("fixture-auth-key\n"), 0600); err != nil {
		t.Fatal(err)
	}
	client, err := NewGigaChat(GigaChatConfig{KeyFile: keyFile})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

var testUUID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$`)

func TestGigaChatRefreshesRejectedToken(t *testing.T) {
	client := newTestGigaChat(t)
	var tokenCalls, completionCalls int
	client.http.Transport = testTransport(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		switch req.URL.String() {
		case gigaChatOAuthURL:
			tokenCalls++
			if err := req.ParseForm(); err != nil || req.PostForm.Get("scope") != "GIGACHAT_API_PERS" ||
				req.Header.Get("Authorization") != "Basic fixture-auth-key" || !testUUID.MatchString(req.Header.Get("RqUID")) {
				t.Fatal("invalid OAuth request")
			}
			expiry := time.Now().Add(time.Hour)
			timestamp := expiry.Unix()
			if tokenCalls == 2 {
				timestamp = expiry.UnixMilli()
			}
			return providerResponse(200, fmt.Sprintf(`{"access_token":"token-%d","expires_at":%d}`, tokenCalls, timestamp)), nil
		case gigaChatBaseURL + "/chat/completions":
			completionCalls++
			var wire struct {
				Model          string
				Messages       []message
				ResponseFormat map[string]any `json:"response_format"`
			}
			if err := json.NewDecoder(req.Body).Decode(&wire); err != nil {
				t.Fatal(err)
			}
			if wire.Model != "GigaChat-2" || wire.ResponseFormat["type"] != "json_schema" || len(wire.Messages) != 2 {
				t.Fatalf("invalid completion request: %#v", wire)
			}
			if req.Header.Get("Authorization") != fmt.Sprintf("Bearer token-%d", tokenCalls) {
				t.Fatal("completion did not use the OAuth token")
			}
			if completionCalls == 2 {
				return providerResponse(http.StatusUnauthorized, "expired"), nil
			}
			return providerResponse(200, `{"choices":[{"message":{"content":"{}"}}]}`), nil
		default:
			t.Fatalf("unexpected destination %s", req.URL)
			return nil, nil
		}
	})
	for range 3 {
		got, err := client.Complete(t.Context(), prompt)
		if string(got) != "{}" || err != nil {
			t.Fatalf("completion = %s, %v", got, err)
		}
	}
	if tokenCalls != 2 || completionCalls != 4 {
		t.Fatalf("OAuth calls = %d, completion calls = %d", tokenCalls, completionCalls)
	}
}

func TestGigaChatSharesOneTokenAcrossConcurrentCalls(t *testing.T) {
	client := newTestGigaChat(t)
	var tokenCalls atomic.Int32
	client.http.Transport = testTransport(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		if req.URL.String() == gigaChatOAuthURL {
			tokenCalls.Add(1)
			return providerResponse(200, fmt.Sprintf(`{"access_token":"shared-token","expires_at":%d}`, time.Now().Add(time.Hour).UnixMilli())), nil
		}
		if req.Header.Get("Authorization") != "Bearer shared-token" {
			t.Error("completion did not use the shared token")
		}
		return providerResponse(200, `{"choices":[{"message":{"content":"{}"}}]}`), nil
	})
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			if _, err := client.Complete(t.Context(), prompt); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	if got := tokenCalls.Load(); got != 1 {
		t.Fatalf("OAuth calls = %d, want 1", got)
	}
}

func TestGigaChatDoesNotExposeOAuthErrorBody(t *testing.T) {
	client := newTestGigaChat(t)
	client.http.Transport = testTransport(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		if req.URL.String() != gigaChatOAuthURL {
			t.Fatal("completion was attempted after OAuth error")
		}
		return providerResponse(http.StatusUnauthorized, "fixture-auth-key"), nil
	})
	_, err := client.Complete(t.Context(), prompt)
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") || strings.Contains(err.Error(), "fixture-auth-key") {
		t.Fatalf("unexpected OAuth error: %v", err)
	}
}

func TestGigaChatOAuthRateLimitIsShared(t *testing.T) {
	client := newTestGigaChat(t)
	calls := 0
	client.http.Transport = testTransport(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		calls++
		res := providerResponse(http.StatusTooManyRequests, "busy")
		res.Header = http.Header{"Retry-After": {"120"}}
		return res, nil
	})
	for range 2 {
		_, err := client.Complete(t.Context(), prompt)
		var limited *RateLimitError
		if !errors.As(err, &limited) || limited.After <= time.Minute {
			t.Fatalf("unexpected OAuth rate limit: %v", err)
		}
	}
	if calls != 1 {
		t.Fatalf("OAuth requested %d times during the cooldown", calls)
	}
}

func TestGigaChatProviderFilterTerminatesCompletion(t *testing.T) {
	client := newTestGigaChat(t)
	client.http.Transport = testTransport(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		if req.URL.String() == gigaChatOAuthURL {
			return providerResponse(200, fmt.Sprintf(`{"access_token":"shared-token","expires_at":%d}`, time.Now().Add(time.Hour).Unix())), nil
		}
		return providerResponse(200, `{"choices":[{"message":{"content":"filtered response body"},"finish_reason":"blacklist"}]}`), nil
	})
	reply, err := client.Complete(t.Context(), prompt)
	if len(reply) != 0 || err == nil || !strings.Contains(err.Error(), "filtered the completion") {
		t.Fatalf("Complete returned %q, err=%v", reply, err)
	}
}
