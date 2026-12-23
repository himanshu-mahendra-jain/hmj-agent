package chat

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRetryAndRateLimitParsing(t *testing.T) {
	// A Retry-After header in seconds is parsed, and an empty or invalid one gives 0.
	if d := ParseRetryAfterHeader("12"); d != 12*time.Second {
		t.Fatalf("expected 12s, got %v", d)
	}
	if d := ParseRetryAfterHeader(""); d != 0 {
		t.Fatalf("expected 0 for empty, got %v", d)
	}
	if d := ParseRetryAfterHeader("invalid"); d != 0 {
		t.Fatalf("expected 0 for invalid, got %v", d)
	}

	// An HTTP date in the future gives the time until it.
	future := time.Now().Add(30 * time.Second).UTC().Format(time.RFC1123Z)
	if d := ParseRetryAfterHeader(future); d <= 0 || d > 35*time.Second {
		// The date is tried again with GMT as its zone, the form HTTP uses.
		futureGMT := time.Now().Add(30 * time.Second).UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT")
		if d2 := ParseRetryAfterHeader(futureGMT); d2 <= 0 || d2 > 35*time.Second {
			t.Fatalf("unexpected duration for future date: %v (gmt: %v)", d, d2)
		}
	}

	// An HTTP date in the past gives 0.
	past := time.Now().Add(-30 * time.Second).UTC().Format(time.RFC1123)
	if d := ParseRetryAfterHeader(past); d != 0 {
		t.Fatalf("expected 0 for past date, got %v", d)
	}

	// ParseRateLimitHint reads the wait from an error body.
	hints := map[string]time.Duration{
		"":                                      0,
		"no hint here":                          0,
		"Please try again in 4m39s":             4*time.Minute + 39*time.Second,
		"Rate limit exceeded. Retry in 1h2m3s.": 1*time.Hour + 2*time.Minute + 3*time.Second,
		"try again in 90 seconds":               90 * time.Second,
		"retry in 2 hours and 15 mins":          2*time.Hour + 15*time.Minute,
	}

	for body, expected := range hints {
		got := ParseRateLimitHint(body)
		if got != expected {
			t.Errorf("for body %q: expected %v, got %v", body, expected, got)
		}
	}

	cfg := DefaultRetryConfig()
	if cfg.MaxRetries != 3 || cfg.InitialBackoff != time.Second {
		t.Fatalf("unexpected DefaultRetryConfig: %+v", cfg)
	}

	if !IsRetryableStatusCode(429) || !IsRetryableStatusCode(503) || IsRetryableStatusCode(200) || IsRetryableStatusCode(400) {
		t.Fatal("unexpected IsRetryableStatusCode results")
	}

	if ParseRetryAfterHeader("15") != 15*time.Second {
		t.Fatal("unexpected ParseRetryAfterHeader result")
	}
}

type dummyNetError struct{}

func (d dummyNetError) Error() string   { return "dummy net error" }
func (d dummyNetError) Timeout() bool   { return true }
func (d dummyNetError) Temporary() bool { return true }

func TestIsRetryableNetError(t *testing.T) {
	if IsRetryableNetError(nil) {
		t.Fatal("nil error should not be retryable")
	}
	if IsRetryableNetError(context.Canceled) {
		t.Fatal("context.Canceled should not be retryable")
	}
	if IsRetryableNetError(context.DeadlineExceeded) {
		t.Fatal("context.DeadlineExceeded should not be retryable")
	}
	if !IsRetryableNetError(dummyNetError{}) {
		t.Fatal("net.Error should be retryable")
	}
	if !IsRetryableNetError(io.EOF) {
		t.Fatal("io.EOF should be retryable")
	}
	if !IsRetryableNetError(io.ErrUnexpectedEOF) {
		t.Fatal("io.ErrUnexpectedEOF should be retryable")
	}
	if !IsRetryableNetError(errors.New("connection reset by peer")) {
		t.Fatal("connection reset should be retryable")
	}
	if !IsRetryableNetError(errors.New("broken pipe")) {
		t.Fatal("broken pipe should be retryable")
	}
	if !IsRetryableNetError(errors.New("connection refused")) {
		t.Fatal("connection refused should be retryable")
	}
	if !IsRetryableNetError(errors.New("i/o timeout")) {
		t.Fatal("timeout should be retryable")
	}
	if IsRetryableNetError(errors.New("permission denied")) {
		t.Fatal("permission denied should not be retryable")
	}
}

// TestRequestErrorsFromTheClient sends real requests and checks which of their failures are
// retried. http.Client wraps each in a *url.Error, which is a net.Error whatever caused it, so
// the failures that every attempt repeats have to be told apart from the passing ones.
func TestRequestErrorsFromTheClient(t *testing.T) {
	tlsServer := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer tlsServer.Close()
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			conn.Close()
		}
	}))
	defer plain.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := "http://" + ln.Addr().String()
	ln.Close()

	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	tests := []struct {
		name, url string
		retry     bool
	}{
		{"certificate from an unknown authority", tlsServer.URL, false},
		{"https to a plain HTTP server", "https://" + strings.TrimPrefix(plain.URL, "http://"), false},
		{"mistyped scheme", "htps://example.invalid/v1", false},
		{"no host", "http:///v1", false},
		{"connection refused", refused, true},
		{"connection closed before a reply", plain.URL, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := client.Post(tc.url, "application/json", strings.NewReader("{}"))
			if err == nil {
				resp.Body.Close()
				t.Fatal("the request succeeded, want an error")
			}
			if got := IsRetryableNetError(err); got != tc.retry {
				t.Errorf("IsRetryableNetError(%v) = %v, want %v", err, got, tc.retry)
			}
		})
	}
}
