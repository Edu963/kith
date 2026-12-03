package llm

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strconv"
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
	if s := h.Get("Retry-After"); s != "" {
		if secs, perr := strconv.Atoi(s); perr == nil {
			return &retryAfterError{error: err, after: time.Duration(secs) * time.Second}
		}
	}
	return err
}

func backoffDelay(base time.Duration, attempt int, err error) time.Duration {
	var ra *retryAfterError
	if errors.As(err, &ra) && ra.after > 0 {
		return min(ra.after, 2*time.Minute)
	}
	d := base << attempt
	jitter := time.Duration(rand.Int64N(int64(d)/4 + 1)) //nolint:gosec // jitter, not security
	return min(d+jitter, 60*time.Second)
}
