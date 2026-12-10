package middleware

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRequestID_GeneratesAndEchoes(t *testing.T) {
	var seen string
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = RequestIDOf(r.Context())
	}))
	req := httptest.NewRequest("GET", "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if seen == "" {
		t.Fatal("expected a request ID in context")
	}
	if got := rec.Header().Get("X-Request-Id"); got != seen {
		t.Errorf("X-Request-Id header %q != context %q", got, seen)
	}
}

func TestRequestID_HonorsValidIncomingHeader(t *testing.T) {
	var seen string
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = RequestIDOf(r.Context())
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Request-Id", "abc-123_DEF")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if seen != "abc-123_DEF" {
		t.Errorf("expected incoming ID, got %q", seen)
	}
}

func TestRequestID_RejectsUnsafeIncomingHeader(t *testing.T) {
	var seen string
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = RequestIDOf(r.Context())
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Request-Id", "a b\ninjected")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if seen == "a b\ninjected" {
		t.Error("unsafe ID should be discarded and replaced with a generated one")
	}
	if seen == "" {
		t.Error("a fresh ID should have been generated")
	}
}

func TestContextLogHandler_AddsRequestID(t *testing.T) {
	var buf bytes.Buffer
	h := ContextLogHandler{Handler: slog.NewJSONHandler(&buf, nil)}
	logger := slog.New(h)

	ctx := context.WithValue(context.Background(), requestIDKey{}, "test-id-99")
	logger.InfoContext(ctx, "hello")

	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("not valid JSON: %v\n%s", err, buf.String())
	}
	if got["request_id"] != "test-id-99" {
		t.Errorf("expected request_id=test-id-99, got %v", got["request_id"])
	}
}

// slog derives child handlers through WithAttrs/WithGroup whenever a caller
// uses logger.With(...) or a group. Those must keep returning a
// ContextLogHandler, or request_id injection silently stops for that logger.
func TestContextLogHandler_SurvivesWithAttrs(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(ContextLogHandler{Handler: slog.NewJSONHandler(&buf, nil)}).
		With("component", "test")

	ctx := context.WithValue(context.Background(), requestIDKey{}, "attrs-id")
	logger.InfoContext(ctx, "hello")

	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("not valid JSON: %v\n%s", err, buf.String())
	}
	if got["request_id"] != "attrs-id" {
		t.Errorf("request_id = %v, want attrs-id (lost through WithAttrs)", got["request_id"])
	}
	if got["component"] != "test" {
		t.Errorf("component = %v, want test", got["component"])
	}
}

func TestContextLogHandler_SurvivesWithGroup(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(ContextLogHandler{Handler: slog.NewJSONHandler(&buf, nil)}).
		WithGroup("req")

	ctx := context.WithValue(context.Background(), requestIDKey{}, "group-id")
	logger.InfoContext(ctx, "hello", "path", "/x")

	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("not valid JSON: %v\n%s", err, buf.String())
	}
	// The record's own attrs land inside the group; request_id is added to the
	// record by Handle, so it stays at the top level either way.
	group, ok := got["req"].(map[string]any)
	if !ok {
		t.Fatalf("expected a %q group, got %v", "req", got)
	}
	if group["path"] != "/x" {
		t.Errorf("grouped attr path = %v, want /x", group["path"])
	}
	if got["request_id"] != "group-id" && group["request_id"] != "group-id" {
		t.Errorf("request_id missing after WithGroup: %v", got)
	}
}

// A logger with no request ID in context must not grow an empty attr.
func TestContextLogHandler_OmitsMissingRequestID(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(ContextLogHandler{Handler: slog.NewJSONHandler(&buf, nil)})

	logger.Info("no context")

	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("not valid JSON: %v\n%s", err, buf.String())
	}
	if _, present := got["request_id"]; present {
		t.Errorf("request_id should be absent without one in context, got %v", got["request_id"])
	}
}
