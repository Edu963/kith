package llm

import (
	"errors"
	"net/http"
	"testing"
	"time"
)

// Regression: base << attempt overflowed for large max_retries and the
// negative delay made rand.Int64N panic.
func TestBackoffDelayLargeAttemptDoesNotOverflow(t *testing.T) {
	for _, attempt := range []int{0, 1, 10, 40, 63, 100, 1000} {
		d := backoffDelay(time.Second, attempt, errors.New("x"))
		if d <= 0 || d > 60*time.Second {
			t.Fatalf("attempt %d: delay %s", attempt, d)
		}
	}
	if d := backoffDelay(0, 5, errors.New("x")); d != 0 {
		t.Fatalf("zero base must not wait, got %s", d)
	}
}

func TestRetryAfterFormats(t *testing.T) {
	future := time.Now().Add(30 * time.Second).UTC().Format(http.TimeFormat)
	cases := []struct {
		header   string
		min, max time.Duration
	}{
		{"", 0, 0},
		{"7", 7 * time.Second, 7 * time.Second},
		{"1.5", 1500 * time.Millisecond, 1500 * time.Millisecond},
		{future, 25 * time.Second, 31 * time.Second},
		{"Mon, 02 Jan 2006 15:04:05 GMT", 0, 0}, // in the past
		{"-3", 0, 0},
		{"soon", 0, 0},
	}
	for _, c := range cases {
		if got := parseRetryAfter(c.header); got < c.min || got > c.max {
			t.Errorf("Retry-After %q = %s, want [%s, %s]", c.header, got, c.min, c.max)
		}
	}
	err := withRetryAfter(errors.New("429"), http.Header{"Retry-After": []string{"2"}})
	if d := backoffDelay(time.Second, 0, err); d != 2*time.Second {
		t.Fatalf("Retry-After not honoured: %s", d)
	}
}
