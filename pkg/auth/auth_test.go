package auth

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestBearerAuthMiddleware_ValidToken(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	token := "test-token-123"
	middleware := BearerAuthMiddleware(logger, token)

	handler := middleware(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("Authorization", "Bearer test-token-123")
	rr := httptest.NewRecorder()

	handler(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("Expected status 200, got %d", rr.Code)
	}
}

func TestBearerAuthMiddleware_InvalidToken(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	token := "test-token-123"
	middleware := BearerAuthMiddleware(logger, token)

	handler := middleware(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("Authorization", "Bearer wrong-token")
	rr := httptest.NewRecorder()

	handler(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Errorf("Expected status 401, got %d", rr.Code)
	}
}

func TestBearerAuthMiddleware_MissingHeader(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	token := "test-token-123"
	middleware := BearerAuthMiddleware(logger, token)

	handler := middleware(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})

	req := httptest.NewRequest("GET", "/test", nil)
	rr := httptest.NewRecorder()

	handler(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Errorf("Expected status 401, got %d", rr.Code)
	}
}

func TestBearerAuthMiddleware_InvalidFormat(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	token := "test-token-123"
	middleware := BearerAuthMiddleware(logger, token)

	handler := middleware(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("Authorization", "InvalidFormat test-token-123")
	rr := httptest.NewRecorder()

	handler(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Errorf("Expected status 401, got %d", rr.Code)
	}
}

func TestBearerAuthMiddleware_EmptyToken_AllowsAccess(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	token := "" // Пустой токен - авторизация отключена
	middleware := BearerAuthMiddleware(logger, token)

	handler := middleware(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})

	req := httptest.NewRequest("GET", "/test", nil)
	// Заголовок Authorization не установлен
	rr := httptest.NewRecorder()

	handler(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("Expected status 200 when token is empty (auth disabled), got %d", rr.Code)
	}
}

func TestBearerAuthMiddleware_NeverLogsSecrets(t *testing.T) {
	const configured = "configured-secret-token-0123456789"
	cases := []struct {
		name   string
		header string
		secret string
	}{
		{name: "invalid token", header: "Bearer supplied-secret-token-9876543210", secret: "supplied-secret-token"},
		{name: "invalid format", header: "Basic supplied-basic-credential-xyz", secret: "supplied-basic-credential"},
		{name: "short invalid token", header: "Bearer abc", secret: "abc"},
		{name: "valid token", header: "Bearer " + configured, secret: configured},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
			handler := BearerAuthMiddleware(logger, configured)(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			})

			req := httptest.NewRequest("GET", "/test", nil)
			req.Header.Set("Authorization", tc.header)
			handler(httptest.NewRecorder(), req)

			logs := buf.String()
			for _, secret := range []string{configured[:8], tc.secret} {
				if strings.Contains(logs, secret) {
					t.Fatalf("logs contain secret material %q:\n%s", secret, logs)
				}
			}
			if strings.Contains(logs, "token_length") || strings.Contains(logs, "expected_length") {
				t.Fatalf("logs contain token length:\n%s", logs)
			}
		})
	}
}
