package provider

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const gigaChatOAuthURL = "https://ngw.devices.sberbank.ru:9443/api/v2/oauth"
const gigaChatBaseURL = "https://api.giga.chat/v1"

type GigaChatConfig struct {
	Model   string
	KeyFile string
	Scope   string
	CAFile  string
}

// NewGigaChat uses the official endpoints. It can extend the system trust
// store for this client without changing certificates for other providers.
func NewGigaChat(config GigaChatConfig) (*Client, error) {
	if config.Model == "" {
		config.Model = "GigaChat-2"
	}
	if config.Scope == "" {
		config.Scope = "GIGACHAT_API_PERS"
	}
	switch config.Scope {
	case "GIGACHAT_API_PERS", "GIGACHAT_API_B2B", "GIGACHAT_API_CORP":
	default:
		return nil, errors.New("invalid TAPIR_LLM_GIGACHAT_SCOPE")
	}
	if config.KeyFile == "" {
		return nil, errors.New("set TAPIR_LLM_GIGACHAT_KEY_FILE to the authorization key file")
	}
	key, err := readGigaChatSecret(config.KeyFile)
	if err != nil {
		return nil, err
	}
	client, err := New(gigaChatBaseURL, config.Model, "")
	if err != nil {
		return nil, err
	}
	if config.CAFile != "" {
		pem, err := os.ReadFile(config.CAFile)
		if err != nil {
			return nil, fmt.Errorf("read TAPIR_LLM_GIGACHAT_CA_FILE: %w", err)
		}
		roots, err := x509.SystemCertPool()
		if err != nil {
			return nil, fmt.Errorf("load system TLS roots: %w", err)
		}
		if !roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("TAPIR_LLM_GIGACHAT_CA_FILE must contain a PEM certificate")
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = &tls.Config{RootCAs: roots}
		client.http.Transport = transport
	}
	client.oauth = &gigaChatOAuth{
		endpoint: gigaChatOAuthURL,
		key:      key,
		scope:    config.Scope,
		client:   client.http,
		gate:     make(chan struct{}, 1),
	}
	return client, nil
}

func readGigaChatSecret(path string) (string, error) {
	// The file is local configuration. Bound reads and avoid including its
	// contents in diagnostics, even if it is an invalid credential.
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open TAPIR_LLM_GIGACHAT_KEY_FILE: %w", err)
	}
	defer file.Close()
	const limit = 4096
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return "", fmt.Errorf("read TAPIR_LLM_GIGACHAT_KEY_FILE: %w", err)
	}
	key := strings.TrimSpace(string(data))
	if len(data) > limit || key == "" || strings.ContainsAny(key, " \t\r\n") {
		return "", errors.New("TAPIR_LLM_GIGACHAT_KEY_FILE must contain the GigaChat authorization key")
	}
	return key, nil
}

type gigaChatOAuth struct {
	endpoint, key, scope string
	client               *http.Client
	gate                 chan struct{}
	access               string
	expires              time.Time
	retryAt              time.Time
}

// token reuses a live token except when the completion endpoint rejected
// that token. Concurrent requests share one refresh and may cancel their wait.
func (a *gigaChatOAuth) token(ctx context.Context, rejected string) (string, error) {
	select {
	case a.gate <- struct{}{}:
		defer func() { <-a.gate }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if a.access != "" && a.access != rejected && time.Until(a.expires) > 30*time.Second {
		return a.access, nil
	}
	if wait := time.Until(a.retryAt); wait > 0 {
		return "", &RateLimitError{After: wait}
	}
	a.access = ""
	reply, err := a.exchange(ctx)
	if err != nil {
		var limit *RateLimitError
		if errors.As(err, &limit) {
			a.retryAt = time.Now().Add(limit.After)
		}
		return "", err
	}
	a.access, a.expires = reply.Access, reply.expiry()
	return a.access, nil
}

type gigaChatToken struct {
	Access    string `json:"access_token"`
	ExpiresAt int64  `json:"expires_at"`
}

func (t gigaChatToken) expiry() time.Time {
	// The documentation includes a seconds example. The API also returns
	// Unix timestamps in milliseconds.
	if t.ExpiresAt >= 1_000_000_000_000 {
		return time.UnixMilli(t.ExpiresAt)
	}
	return time.Unix(t.ExpiresAt, 0)
}

func (a *gigaChatOAuth) exchange(ctx context.Context) (gigaChatToken, error) {
	var token gigaChatToken
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	form := url.Values{"scope": {a.scope}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return token, err
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return token, err
	}
	id[6] = (id[6] & 0x0f) | 0x40
	id[8] = (id[8] & 0x3f) | 0x80
	req.Header.Set("RqUID", fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:]))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Basic "+a.key)
	res, err := a.client.Do(req)
	if err != nil {
		return token, fmt.Errorf("GigaChat OAuth: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusTooManyRequests {
		return token, &RateLimitError{retryAfter(res.Header.Get("Retry-After"), time.Now())}
	}
	if res.StatusCode != http.StatusOK {
		return token, fmt.Errorf("GigaChat OAuth returned HTTP %d", res.StatusCode)
	}
	const limit = 32 << 10
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return token, fmt.Errorf("read GigaChat OAuth response: %w", err)
	}
	if len(data) > limit || json.Unmarshal(data, &token) != nil || token.Access == "" ||
		strings.ContainsAny(token.Access, " \t\r\n") || !time.Now().Before(token.expiry()) {
		return token, errors.New("GigaChat OAuth returned an invalid token or expiration")
	}
	return token, nil
}
