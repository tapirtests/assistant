// Package provider calls an OpenAI-compatible chat-completions endpoint.
package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const MaxTokens = 8192
const Temperature = 0

func (c *Client) Model() string { return c.model }

type Client struct {
	url, model, key string
	http            *http.Client
}

func New(base, model, key string) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.TrimSpace(model) == "" {
		return nil, errors.New("set TAPIR_LLM_BASE_URL and TAPIR_LLM_MODEL")
	}
	local := u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()
	if u.Scheme != "https" && !(local && u.Scheme == "http") {
		return nil, errors.New("model endpoint requires HTTPS or loopback HTTP")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/chat/completions"
	return &Client{u.String(), model, key, &http.Client{Timeout: 150 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (c *Client) Complete(ctx context.Context, payload []byte) ([]byte, error) {
	var data map[string]json.RawMessage
	if err := json.Unmarshal(payload, &data); err != nil {
		return nil, err
	}
	var system string
	if err := json.Unmarshal(data["instructions"], &system); err != nil {
		return nil, err
	}
	delete(data, "instructions")
	content, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]any{"model": c.model, "temperature": Temperature, "max_tokens": MaxTokens, "response_format": map[string]string{"type": "json_object"}, "messages": []message{{"system", system}, {"user", string(content)}}})
	if err != nil {
		return nil, err
	}
	for attempt := 0; ; attempt++ {
		result, retry, err := c.call(ctx, body)
		var limit *RateLimitError
		wait := 750 * time.Millisecond
		maxRetries := 1
		if errors.As(err, &limit) {
			wait = limit.After
			maxRetries = 2
		}
		if !retry || attempt >= maxRetries || wait > time.Minute || ctx.Err() != nil {
			return result, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

func (c *Client) call(ctx context.Context, body []byte) ([]byte, bool, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", c.url, bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF), err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusTooManyRequests {
		return nil, true, &RateLimitError{retryAfter(res.Header.Get("Retry-After"), time.Now())}
	}
	if res.StatusCode != 200 {
		return nil, res.StatusCode == 502 || res.StatusCode == 503 || res.StatusCode == 504, fmt.Errorf("model endpoint returned HTTP %d", res.StatusCode)
	}
	const limit = 2 << 20
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, false, err
	}
	if len(raw) > limit {
		return nil, false, errors.New("model reply exceeds 2 MiB")
	}
	var response struct {
		Usage   *Usage `json:"usage"`
		Choices []struct {
			Message      message
			FinishReason string `json:"finish_reason"`
		}
	}
	if err = json.Unmarshal(raw, &response); err != nil {
		return nil, false, err
	}
	if u, ok := ctx.Value(usageKey{}).(*Usage); ok && response.Usage != nil {
		u.Prompt += response.Usage.Prompt
		u.Completion += response.Usage.Completion
	}
	if len(response.Choices) == 0 {
		return nil, false, errors.New("model returned no choices")
	}
	choice := response.Choices[0]
	if choice.FinishReason == "length" {
		return nil, false, errors.New("model output reached the token limit")
	}
	return []byte(choice.Message.Content), false, nil
}

// RateLimitError carries the provider's requested pause to the local HTTP client.
type RateLimitError struct{ After time.Duration }

func (e *RateLimitError) Error() string {
	return "model endpoint rate limit (HTTP 429); retry after " + e.After.String()
}
func retryAfter(raw string, now time.Time) time.Duration {
	if n, e := strconv.ParseUint(raw, 10, 31); e == nil {
		return time.Duration(n) * time.Second
	}
	if d, e := http.ParseTime(raw); e == nil {
		return max(d.Sub(now), 0)
	}
	return 15 * time.Second
}

type Usage struct {
	Prompt     int `json:"prompt_tokens"`
	Completion int `json:"completion_tokens"`
}
type usageKey struct{}

// Measure attaches a per-chat accumulator; calls within a chat are sequential.
func Measure(ctx context.Context) (context.Context, *Usage) {
	u := new(Usage)
	return context.WithValue(ctx, usageKey{}, u), u
}
