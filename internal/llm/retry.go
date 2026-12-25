package llm

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type retryPolicy struct {
	max  int
	base time.Duration
	log  *slog.Logger
}

// withRetry runs one streamed attempt at a time and retries retryable
// failures with exponential backoff (honouring Retry-After), as long as no
// text has been passed to onText yet: once a person has seen part of an
// answer, a retry would show it twice.
func withRetry(ctx context.Context, p retryPolicy, onText func(string), once func(context.Context, func(string)) (*Response, error)) (*Response, error) {
	var lastErr error
	for attempt := 0; attempt <= p.max; attempt++ {
		emitted := false
		wrapped := func(d string) {
			emitted = true
			if onText != nil {
				onText(d)
			}
		}
		resp, err := once(ctx, wrapped)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if emitted || !IsRetryable(err) || attempt == p.max || ctx.Err() != nil {
			break
		}
		delay := backoffDelay(p.base, attempt, err)
		p.log.Warn("model call failed; retrying", "attempt", attempt+1, "retry_in", delay.String(), "err", err)
		select {
		case <-ctx.Done():
			return nil, errors.Join(lastErr, ctx.Err())
		case <-time.After(delay):
		}
	}
	return nil, lastErr
}

type retryAfterError struct {
	error
	after time.Duration
}

func (e *retryAfterError) Unwrap() error { return e.error }

// withRetryAfter wraps err with the response's Retry-After delay, if any.
func withRetryAfter(err error, h http.Header) error {
	if h == nil {
		return err
	}
	if d := parseRetryAfter(h.Get("Retry-After")); d > 0 {
		return &retryAfterError{error: err, after: d}
	}
	return err
}

// parseRetryAfter reads a Retry-After value: delay-seconds (fractions too,
// as some gateways send) or an HTTP-date (RFC 9110). It returns 0 if absent,
// invalid or already past.
func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.ParseFloat(v, 64); err == nil {
		if secs > 0 && secs < 86400 {
			return time.Duration(secs * float64(time.Second))
		}
		return 0
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(time.Until(t), 0)
	}
	return 0
}

func backoffDelay(base time.Duration, attempt int, err error) time.Duration {
	var ra *retryAfterError
	if errors.As(err, &ra) && ra.after > 0 {
		return min(ra.after, 2*time.Minute)
	}
	const maxDelay = 60 * time.Second
	// Double without shifting past maxDelay: base << attempt overflows for
	// large max_retries, and a negative d makes rand.Int64N panic.
	if base <= 0 {
		return 0
	}
	d := base
	for i := 0; i < attempt && d < maxDelay; i++ {
		d *= 2
	}
	d = min(d, maxDelay)
	jitter := time.Duration(rand.Int64N(int64(d)/4 + 1)) //nolint:gosec // jitter, not security
	return min(d+jitter, maxDelay)
}
