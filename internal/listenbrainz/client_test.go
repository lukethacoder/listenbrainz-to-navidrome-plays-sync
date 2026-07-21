package listenbrainz

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestIsTransient(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"url error (dropped connection)", &url.Error{Op: "Get", Err: errors.New("EOF")}, true},
		{"unexpected EOF (server dropped mid-response)", &url.Error{Op: "Get", Err: io.ErrUnexpectedEOF}, true},
		{"net timeout", timeoutErr{}, true},
		{"plain error", errors.New("HTTP 400: bad request"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isTransient(tt.err); got != tt.want {
				t.Errorf("isTransient(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

// timeoutErr is a net.Error reporting a timeout, mimicking a stalled request.
type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

var _ net.Error = timeoutErr{}

// flakyTransport fails the first n round-trips with a transient network error,
// then serves a canned one-listen page.
type flakyTransport struct {
	failures int
	calls    int
}

func (f *flakyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	f.calls++
	if f.calls <= f.failures {
		return nil, &url.Error{Op: "Get", URL: req.URL.String(), Err: errors.New("connection reset by peer")}
	}
	body := fmt.Sprintf(
		`{"payload":{"listens":[{"listened_at":%d,"track_metadata":{"artist_name":"A","track_name":"T"}}]}}`,
		time.Now().Unix()-1)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(bytes.NewBufferString(body)),
	}, nil
}

// withFastBackoff swaps the retry backoff for a near-instant one for the
// duration of the test.
func withFastBackoff(t *testing.T) {
	t.Helper()
	old := backoff
	backoff = func(int) time.Duration { return time.Millisecond }
	t.Cleanup(func() { backoff = old })
}

func TestGetListensRetriesTransientError(t *testing.T) {
	withFastBackoff(t)

	transport := &flakyTransport{failures: 2}
	c := &Client{username: "user", http: &http.Client{Transport: transport}}

	listens, err := c.GetListens(context.Background(), time.Now().Unix())
	if err != nil {
		t.Fatalf("expected success after retries, got: %v", err)
	}
	if len(listens) != 1 {
		t.Fatalf("expected 1 listen, got %d", len(listens))
	}
	if transport.calls != 3 {
		t.Fatalf("expected 3 attempts (2 failures + 1 success), got %d", transport.calls)
	}
}

func TestGetListensGivesUpAfterMaxRetries(t *testing.T) {
	withFastBackoff(t)

	transport := &flakyTransport{failures: 99}
	c := &Client{username: "user", http: &http.Client{Transport: transport}}

	_, err := c.GetListens(context.Background(), time.Now().Unix())
	if err == nil {
		t.Fatal("expected error after exhausting retries")
	}
	if transport.calls != maxRetries+1 {
		t.Fatalf("expected %d attempts, got %d", maxRetries+1, transport.calls)
	}
}

func TestGetListensFatalErrorNotRetried(t *testing.T) {
	withFastBackoff(t)

	// A 400 is a definitive server response, not a transient network blip.
	transport := &fatalTransport{}
	c := &Client{username: "user", http: &http.Client{Transport: transport}}

	if _, err := c.GetListens(context.Background(), time.Now().Unix()); err == nil {
		t.Fatal("expected error")
	}
	if transport.calls != 1 {
		t.Fatalf("expected exactly 1 attempt (no retry), got %d", transport.calls)
	}
}

type fatalTransport struct{ calls int }

func (f *fatalTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	f.calls++
	return &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{},
		Body:       io.NopCloser(bytes.NewBufferString(`{"error":"bad request"}`)),
	}, nil
}
