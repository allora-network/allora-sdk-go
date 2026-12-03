package allora

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/brynbellomy/go-utils/errors"
	"github.com/rs/zerolog"

	"github.com/allora-network/allora-sdk-go/internal/backoff"
)

// BackoffTransport retries idempotent requests with exponential backoff.
// logger is a pointer so WithLogger applied after WithDefaultBackoff still works.
type BackoffTransport struct {
	roundTripper          http.RoundTripper
	baseDelay             time.Duration
	maxDelay              time.Duration
	jitterFrac            float64
	maxAttempts           int
	retryAfterReadTimeout time.Duration
	logger                *zerolog.Logger
	nowFn                 func() time.Time
	sleepFn               func(context.Context, time.Duration) error
}

// The delay defaults are backoff.HTTPRetryPolicy (a test pins that they
// match); they stay constants because the options set the fields directly.
const (
	defaultBaseDelay             = 1 * time.Second
	defaultMaxDelay              = 30 * time.Second
	defaultJitterFrac            = 0.1
	defaultMaxAttempts           = 5
	defaultRetryAfterReadTimeout = 500 * time.Millisecond
)

func NewBackoffTransport(roundTripper http.RoundTripper) http.RoundTripper {
	nop := zerolog.Nop()
	return &BackoffTransport{
		roundTripper:          roundTripper,
		baseDelay:             defaultBaseDelay,
		maxDelay:              defaultMaxDelay,
		jitterFrac:            defaultJitterFrac,
		maxAttempts:           defaultMaxAttempts,
		retryAfterReadTimeout: defaultRetryAfterReadTimeout,
		logger:                &nop,
	}
}

func (bt *BackoffTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := bt.roundTripper
	if base == nil {
		base = http.DefaultTransport
	}

	baseDelay := bt.baseDelay
	if baseDelay <= 0 {
		baseDelay = defaultBaseDelay
	}
	maxDelay := bt.maxDelay
	if maxDelay <= 0 {
		maxDelay = defaultMaxDelay
	}
	jitterFrac := bt.jitterFrac
	if math.IsNaN(jitterFrac) || math.IsInf(jitterFrac, 0) || jitterFrac <= 0 {
		jitterFrac = 0
	}
	maxAttempts := bt.maxAttempts
	if maxAttempts <= 0 {
		maxAttempts = defaultMaxAttempts
	}
	readTimeout := bt.retryAfterReadTimeout
	if readTimeout <= 0 {
		readTimeout = defaultRetryAfterReadTimeout
	}
	nowFn := bt.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	sleepFn := bt.sleepFn
	if sleepFn == nil {
		sleepFn = sleepWithContext
	}

	policy := backoff.Policy{Base: baseDelay, Max: maxDelay, JitterFrac: jitterFrac}

	for attempt := 0; attempt < maxAttempts; attempt++ {
		attemptReq := req.Clone(req.Context())
		if attempt > 0 {
			if err := resetBody(attemptReq); err != nil {
				return nil, err
			}
		}

		resp, err := base.RoundTrip(attemptReq)
		if err != nil {
			err = classifyTransportError(req, err)
		}
		if err == nil && (resp == nil || !isRetryableStatus(resp.StatusCode)) {
			return resp, nil
		}

		if req.Context().Err() != nil {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			return nil, req.Context().Err()
		}

		shouldRetry := false
		if err != nil {
			shouldRetry = errors.IsRetryable(err)
		} else if resp != nil && isRetryableStatus(resp.StatusCode) {
			shouldRetry = true
		}

		// Only retry idempotent methods with a replayable body.
		// Annotate non-idempotent veto so callers are not told a POST is safe to retry.
		if shouldRetry && (!isIdempotent(req.Method) || !canReplayBody(req)) {
			shouldRetry = false
			if err != nil {
				err = errors.WithMetadata(err, errors.NonRetryable)
			}
		}

		if !shouldRetry {
			if resp != nil {
				return resp, nil
			}
			return nil, err
		}

		// Last attempt: return the response/error so callers see status + body.
		if attempt+1 >= maxAttempts {
			if resp != nil {
				return resp, nil
			}
			return nil, err
		}

		var retryAfter time.Duration
		var hasRetryAfter bool
		if err == nil && resp != nil {
			retryAfter, hasRetryAfter = backoff.ParseRetryAfterOK(resp.Header.Get("Retry-After"))
			if !hasRetryAfter && resp.StatusCode == http.StatusTooManyRequests {
				retryAfter, hasRetryAfter = read429RetryAfter(req.Context(), resp, readTimeout)
			}
		}

		if ctxErr := req.Context().Err(); ctxErr != nil {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			return nil, ctxErr
		}

		// A server Retry-After (header or 429 JSON body) replaces the exponential
		// delay. Both get jitter; only the exponential delay is limited to maxDelay.
		var sleep time.Duration
		if hasRetryAfter {
			sleep = policy.Jitter(retryAfter)
		} else {
			sleep = policy.CappedDelay(attempt)
		}

		// Don't sleep past the request context's deadline; return the last
		// response or error immediately rather than waiting until timeout.
		if sleep > 0 {
			if deadline, ok := req.Context().Deadline(); ok && !nowFn().Add(sleep).Before(deadline) {
				if resp != nil {
					return resp, nil
				}
				return nil, err
			}
		}

		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}

		log := zerolog.Nop()
		if bt.logger != nil {
			log = *bt.logger
		}
		log.Warn().
			Str("method", req.Method).
			Str("url", req.URL.String()).
			Int("attempt", attempt+1).
			Dur("backoff", sleep).
			Msg("retrying HTTP request")

		if sleep > 0 {
			if sleepErr := sleepFn(req.Context(), sleep); sleepErr != nil {
				return nil, sleepErr
			}
		} else if ctxErr := req.Context().Err(); ctxErr != nil {
			return nil, ctxErr
		}
	}

	return nil, errors.New("backoff: exhausted attempts")
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		if !timer.Stop() {
			<-timer.C
		}
		return ctx.Err()
	}
}

func isIdempotent(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	default:
		return false
	}
}

func canReplayBody(r *http.Request) bool {
	if r.Body == nil {
		return true
	}
	return r.GetBody != nil
}

func resetBody(r *http.Request) error {
	if r.Body == nil {
		return nil
	}
	if r.GetBody == nil {
		return errors.Errorf("request body is not replayable for retries")
	}
	_ = r.Body.Close()
	nb, err := r.GetBody()
	if err != nil {
		return err
	}
	r.Body = nb
	return nil
}

// isRetryableStatus reports HTTP statuses the transport may retry:
// 408, 429 and every 5xx. See backoff.RetryableStatus.
func isRetryableStatus(code int) bool {
	return backoff.RetryableStatus(code)
}

// classifyTransportError annotates an error returned by a round trip of req
// with its fault and retryability so callers can use errors.IsRetryable /
// errors.GetFault without re-deriving the answer.
func classifyTransportError(req *http.Request, err error) error {
	if err == nil {
		return nil
	}
	fault := errors.FaultUpstream
	retry := errors.NonRetryable
	switch {
	case req.Context().Err() != nil:
		// Caller aborted (cancel or request-context deadline): not upstream.
		fault = errors.FaultCaller
	case isTransient(err):
		retry = errors.Retryable
	case isCallerTransportError(err):
		fault = errors.FaultCaller
	}
	host := ""
	if req.URL != nil {
		host = req.URL.Host
	}
	return errors.Wrap(err, "forge http request failed",
		fault, retry,
		"method", req.Method, "host", host,
	)
}

func isTransient(err error) bool {
	return backoff.IsTransient(err)
}

// isCallerTransportError reports config/request-construction failures (bad
// base URL scheme, unparseable URL) rather than upstream outages.
func isCallerTransportError(err error) bool {
	msg := err.Error()
	if strings.Contains(msg, "unsupported protocol scheme") ||
		strings.Contains(msg, "invalid URL") {
		return true
	}
	ue, ok := errors.AsType[*url.Error](err)
	return ok && ue.Op == "parse"
}

const maxRetryAfterBodyBytes = 4096

type restoredBody struct {
	io.Reader
	io.Closer
}

type onceCloser struct {
	io.ReadCloser
	once sync.Once
	err  error
}

func (oc *onceCloser) Close() error {
	oc.once.Do(func() {
		oc.err = oc.ReadCloser.Close()
	})
	return oc.err
}

func read429RetryAfter(ctx context.Context, resp *http.Response, timeout time.Duration) (time.Duration, bool) {
	if resp == nil || resp.Body == nil {
		return 0, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return 0, false
	}
	if timeout <= 0 {
		timeout = defaultRetryAfterReadTimeout
	}
	if ctx.Done() == nil {
		if deadline, ok := ctx.Deadline(); ok {
			rem := time.Until(deadline)
			if rem <= 0 {
				return 0, false
			}
			if rem < timeout {
				timeout = rem
			}
		}
	}

	origBody := &onceCloser{ReadCloser: resp.Body}

	type bodyReadResult struct {
		prefix []byte
		err    error
	}
	done := make(chan bodyReadResult, 1)
	go func() {
		p, err := io.ReadAll(io.LimitReader(origBody, maxRetryAfterBodyBytes))
		done <- bodyReadResult{prefix: p, err: err}
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	var res bodyReadResult
	var aborted bool
	select {
	case res = <-done:
	case <-timer.C:
		select {
		case res = <-done:
		default:
			_ = origBody.Close()
			res = <-done
			aborted = true
		}
	case <-ctx.Done():
		select {
		case res = <-done:
		default:
			_ = origBody.Close()
			res = <-done
			aborted = true
		}
	}

	resp.Body = restoredBody{
		Reader: io.MultiReader(bytes.NewReader(res.prefix), origBody),
		Closer: origBody,
	}
	if aborted || res.err != nil || len(res.prefix) == 0 {
		return 0, false
	}
	var payload struct {
		RetryAfter *float64 `json:"retry_after"`
	}
	if err := json.Unmarshal(res.prefix, &payload); err != nil || payload.RetryAfter == nil {
		return 0, false
	}
	secs := *payload.RetryAfter
	if math.IsNaN(secs) || math.IsInf(secs, 0) || secs < 0 {
		return 0, false
	}
	ns := secs * float64(time.Second)
	if ns >= float64(1<<63) {
		return time.Duration(math.MaxInt64), true
	}
	return time.Duration(ns), true
}
