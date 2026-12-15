package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func decodeLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()

	var lines []map[string]any

	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}

		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("la linea no es JSON: %q", line)
		}

		lines = append(lines, entry)
	}

	return lines
}

func withLogger(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buf bytes.Buffer

	previous := slog.Default()
	slog.SetDefault(New(&buf, slog.LevelInfo))
	t.Cleanup(func() { slog.SetDefault(previous) })

	return &buf
}

func TestMiddlewareAddsRequestIDToLogs(t *testing.T) {
	buf := withLogger(t)

	handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slog.WarnContext(r.Context(), "security: forbidden")
		w.WriteHeader(http.StatusForbidden)
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/roles", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	id := rec.Header().Get(HeaderRequestID)
	if id == "" {
		t.Fatal("la respuesta no lleva X-Request-Id")
	}

	lines := decodeLines(t, buf)
	if len(lines) != 2 {
		t.Fatalf("se esperaban 2 lineas, hay %d: %s", len(lines), buf.String())
	}

	if lines[0]["level"] != "WARN" || lines[0]["request_id"] != id {
		t.Fatalf("aviso sin nivel o sin request_id: %v", lines[0])
	}

	if lines[1]["msg"] != "http request" || lines[1]["status"] != float64(http.StatusForbidden) ||
		lines[1]["request_id"] != id {
		t.Fatalf("linea de acceso incorrecta: %v", lines[1])
	}
}

func TestMiddlewareKeepsValidIncomingID(t *testing.T) {
	withLogger(t)

	handler := Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	cases := map[string]bool{
		"abc-123_DEF":                 true,
		"con espacio":                 false,
		"salto\nde linea":             false,
		strings.Repeat("a", 65):       false,
		"7d6f1c2e-0b7a-4c3e-9a51-1f2": true,
	}

	for incoming, keep := range cases {
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Header.Set(HeaderRequestID, incoming)

		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		got := rec.Header().Get(HeaderRequestID)
		if (got == incoming) != keep {
			t.Fatalf("entrada %q: respuesta %q, conservar=%t", incoming, got, keep)
		}
	}
}

func TestMiddlewareSkipsHealth(t *testing.T) {
	buf := withLogger(t)

	handler := Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/health", nil))

	if buf.Len() != 0 {
		t.Fatalf("/health no debe registrarse: %s", buf.String())
	}
}

func TestMiddlewareSkipsHealthDetails(t *testing.T) {
	buf := withLogger(t)

	handler := Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/health/details", nil))

	if buf.Len() != 0 {
		t.Fatalf("/health/details no debe registrarse: %s", buf.String())
	}
}

func TestParseLevel(t *testing.T) {
	cases := map[string]slog.Level{
		"":        slog.LevelInfo,
		"DEBUG":   slog.LevelDebug,
		"warning": slog.LevelWarn,
		"error":   slog.LevelError,
		"otro":    slog.LevelInfo,
	}

	for value, want := range cases {
		if got := ParseLevel(value); got != want {
			t.Fatalf("ParseLevel(%q) = %v, want %v", value, got, want)
		}
	}
}

func TestUserIDIsAdded(t *testing.T) {
	buf := withLogger(t)

	ctx := WithUserID(WithRequestID(context.Background(), "req-1"), "user-1")
	slog.InfoContext(ctx, "con usuario")
	slog.InfoContext(ctx, "con usuario explicito", "user_id", "otro")

	lines := decodeLines(t, buf)
	if lines[0]["user_id"] != "user-1" || lines[0]["request_id"] != "req-1" {
		t.Fatalf("primera linea: %v", lines[0])
	}

	if lines[1]["user_id"] != "otro" {
		t.Fatalf("no debe duplicar user_id: %v", lines[1])
	}
}
