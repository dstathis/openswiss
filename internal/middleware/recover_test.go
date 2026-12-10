package middleware

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A panic in one handler must not take the process down with it. Without
// Recover a single bad request kills every in-flight request on the server.
func TestRecover_TurnsPanicIntoFiveHundred(t *testing.T) {
	var logged bytes.Buffer
	restore := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(restore) })

	h := Recover(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))

	rec := httptest.NewRecorder()
	// The panic must be swallowed here; if it escapes, the test itself fails.
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/explode", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
	out := logged.String()
	for _, want := range []string{"panic recovered", "boom", "/explode"} {
		if !strings.Contains(out, want) {
			t.Errorf("log should mention %q, got: %s", want, out)
		}
	}
	if !strings.Contains(out, "stack") {
		t.Error("log should carry a stack trace")
	}
}

// http.ErrAbortHandler is the documented way for a handler to abandon a
// response. Swallowing it would turn a deliberate abort into a bogus 500, so
// Recover has to let that one through.
func TestRecover_RepanicsErrAbortHandler(t *testing.T) {
	h := Recover(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))

	defer func() {
		rec := recover()
		if rec == nil {
			t.Fatal("ErrAbortHandler should propagate, not be converted to a 500")
		}
		if rec != http.ErrAbortHandler {
			t.Errorf("re-panicked with %v, want http.ErrAbortHandler", rec)
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/abort", nil))
}

func TestRecover_PassesThroughNormalResponses(t *testing.T) {
	h := Recover(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		w.Write([]byte("fine"))
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/ok", nil))

	if rec.Code != http.StatusTeapot {
		t.Errorf("status = %d, want 418", rec.Code)
	}
	if got := rec.Body.String(); got != "fine" {
		t.Errorf("body = %q, want %q", got, "fine")
	}
}
