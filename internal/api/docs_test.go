package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSwaggerUI(t *testing.T) {
	handler := New(nil, nil)
	for _, test := range []struct {
		path, mediaType, content string
	}{
		{"/docs/", "text/html", "<title>Tapir Assistant API</title>"},
		{"/docs/initialize.js", "javascript", `url: "/openapi.json"`},
		{"/docs/swagger-ui-bundle.js", "javascript", "SwaggerUIBundle"},
		{"/docs/swagger-ui.css", "text/css", ".swagger-ui"},
		{"/docs/LICENSE", "text/plain", "Apache License"},
	} {
		t.Run(test.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8090"+test.path, nil)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Type"), test.mediaType) {
				t.Fatalf("status = %d, Content-Type = %q", w.Code, w.Header().Get("Content-Type"))
			}
			if !strings.Contains(w.Body.String(), test.content) {
				t.Fatalf("%s does not contain %q", test.path, test.content)
			}
			if !strings.Contains(w.Header().Get("Content-Security-Policy"), "connect-src 'self'") {
				t.Fatal("documentation can connect to external origins")
			}
		})
	}

	redirect := httptest.NewRecorder()
	handler.ServeHTTP(redirect, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8090/docs", nil))
	if redirect.Code != http.StatusMovedPermanently || redirect.Header().Get("Location") != "/docs/" {
		t.Fatalf("unexpected docs redirect %d %q", redirect.Code, redirect.Header().Get("Location"))
	}
	spec := httptest.NewRecorder()
	handler.ServeHTTP(spec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8090/openapi.json", nil))
	if spec.Code != http.StatusOK || !json.Valid(spec.Body.Bytes()) {
		t.Fatalf("invalid OpenAPI response (HTTP %d)", spec.Code)
	}
	outside := httptest.NewRecorder()
	handler.ServeHTTP(outside, httptest.NewRequest(http.MethodGet, "http://outside.example/docs/", nil))
	if outside.Code != http.StatusForbidden {
		t.Fatalf("external hostname returned HTTP %d", outside.Code)
	}
}
