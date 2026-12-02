// Package backoff holds the retry delay primitive (Policy) shared by the Forge
// HTTP API client (BackoffTransport) and the chain client pool
// (pool.ClientPoolManager), alongside HTTP-only helpers (RetryableStatus,
// ParseRetryAfter, ParseRetryAfterOK, IsTransient) used solely by the API
// client (the pool decides retries on gRPC status codes).
//
// What each side does with a delay stays with that side. The API transport
// retries one endpoint in a loop; the pool penalises an endpoint and fails over
// to the next one.
package backoff

import (
	"errors"
	"io"
	"math"
	"math/rand"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Policy describes exponential backoff with symmetric jitter.
//
// The nominal delay after n failures is Base * 2^n, limited to Max. Jitter
// then scales it by a factor drawn uniformly from [1-JitterFrac, 1+JitterFrac],
// clamped at zero.
type Policy struct {
	Base       time.Duration
	Max        time.Duration
	JitterFrac float64
}

var (
	// FailoverPolicy is the pool's per-endpoint penalty policy. The base is
	// short because the pool moves on to another endpoint at once; the delay
	// only keeps a failing endpoint out of rotation for a while.
	FailoverPolicy = Policy{Base: 100 * time.Millisecond, Max: 30 * time.Second, JitterFrac: 0.1}

	// HTTPRetryPolicy is the API client's same-endpoint retry policy. The base
	// is longer because the next attempt goes to the same server, which needs
	// time to recover. A server Retry-After takes precedence.
	HTTPRetryPolicy = Policy{Base: 1 * time.Second, Max: 30 * time.Second, JitterFrac: 0.1}
)

// maxDurationFloat is 2^63, the smallest float64 that overflows int64 /
// time.Duration. Note that float64(math.MaxInt64) itself rounds up to 2^63.
const maxDurationFloat = float64(1 << 63)

func durationFromFloat(scaled float64) time.Duration {
	if math.IsNaN(scaled) {
		return 0
	}
	if scaled >= maxDurationFloat {
		return time.Duration(math.MaxInt64)
	}
	if scaled <= float64(math.MinInt64) {
		return time.Duration(math.MinInt64)
	}
	return time.Duration(scaled)
}

// Exp returns the nominal delay after n failures: Base * 2^n, limited to Max,
// without jitter. It saturates at Max instead of overflowing. A negative n
// divides Base by 2^-n.
func (p Policy) Exp(n int) time.Duration {
	if n < 0 {
		d := float64(p.Base) * math.Pow(2, float64(n))
		if d > float64(p.Max) {
			return p.Max
		}
		return durationFromFloat(d)
	}
	return p.expInt(n)
}

func (p Policy) expInt(n int) time.Duration {
	if p.Base <= 0 {
		// A non-positive base never grows towards Max. Keep the plain product
		// the pool always computed for it, with n limited to 30 as it was.
		return min(p.Base*time.Duration(1<<min(n, 30)), p.Max)
	}
	d := p.Base
	for i := 0; i < n && d <= p.Max; i++ {
		if d > p.Max/2 {
			d = p.Max
			break
		}
		d *= 2
	}
	return min(d, p.Max)
}

// expFloat is Exp as a float64, so a negative n keeps its fraction until
// jitter is applied.
func (p Policy) expFloat(n int) float64 {
	if n < 0 {
		d := float64(p.Base) * math.Pow(2, float64(n))
		if d > float64(p.Max) {
			d = float64(p.Max)
		}
		return d
	}
	return float64(p.expInt(n))
}

// randFloat64 is the uniform [0, 1) source for jitter; overridden in tests to
// verify zero-jitter paths do not consume the global RNG.
var randFloat64 = rand.Float64

func sanitizeJitterFrac(f float64) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 {
		return 0
	}
	return f
}

// Delay returns Exp(n) with jitter. The jitter is applied after the Max
// limit, so a delay can exceed Max by up to JitterFrac. This is the pool's
// behaviour.
func (p Policy) Delay(n int) time.Duration {
	if sanitizeJitterFrac(p.JitterFrac) == 0 {
		return p.Exp(n)
	}
	return p.delay(n, randFloat64())
}

// CappedDelay returns Delay(n) limited to Max, so the jitter never pushes a
// delay past Max. This is the API transport's behaviour.
//
// One detail keeps the transport's existing results: for n == 0 the nominal
// delay is Base itself, not min(Base, Max). This only matters when Base > Max,
// and the final Max limit still applies.
func (p Policy) CappedDelay(n int) time.Duration {
	if sanitizeJitterFrac(p.JitterFrac) == 0 {
		if n == 0 {
			return min(p.Base, p.Max)
		}
		return p.Exp(n)
	}
	return p.cappedDelay(n, randFloat64())
}

// Jitter scales d by a factor drawn uniformly from [1-JitterFrac,
// 1+JitterFrac], clamped at zero. It does not apply Max.
func (p Policy) Jitter(d time.Duration) time.Duration {
	if sanitizeJitterFrac(p.JitterFrac) == 0 {
		return d
	}
	return p.jitter(float64(d), randFloat64())
}

func (p Policy) delay(n int, r float64) time.Duration {
	return p.jitter(p.expFloat(n), r)
}

func (p Policy) cappedDelay(n int, r float64) time.Duration {
	nominal := p.expFloat(n)
	if n == 0 {
		nominal = float64(p.Base)
	}
	return min(p.jitter(nominal, r), p.Max)
}

// jitter applies the jitter for one uniform draw r in [0, 1).
func (p Policy) jitter(d, r float64) time.Duration {
	frac := sanitizeJitterFrac(p.JitterFrac)
	if frac == 0 {
		return durationFromFloat(d)
	}
	factor := math.Max(0, 1+(r*2-1)*frac)
	return durationFromFloat(d * factor)
}

// RetryableStatus reports whether an HTTP status is worth retrying on the
// same endpoint: 408 Request Timeout, 429 Too Many Requests, and every 5xx (500-599).
func RetryableStatus(code int) bool {
	if code == http.StatusTooManyRequests || code == http.StatusRequestTimeout {
		return true
	}
	return code >= 500 && code <= 599
}

// ParseRetryAfterOK parses a Retry-After header value: either non-negative
// whole seconds or an HTTP date.
//
// It returns (0, true) for literal "0" or a past HTTP date, (d, true) for a
// valid positive delay (saturated to math.MaxInt64 on overflow), and (0, false)
// for an empty, negative, or unparseable value.
func ParseRetryAfterOK(v string) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" || strings.HasPrefix(v, "-") {
		return 0, false
	}
	if secs, err := strconv.ParseInt(v, 10, 64); err == nil {
		if secs < 0 {
			return 0, false
		}
		const maxSecs = math.MaxInt64 / int64(time.Second)
		if secs > maxSecs {
			return time.Duration(math.MaxInt64), true
		}
		return time.Duration(secs) * time.Second, true
	} else if errors.Is(err, strconv.ErrRange) && secs == math.MaxInt64 {
		return time.Duration(math.MaxInt64), true
	}
	if t, err := http.ParseTime(v); err == nil {
		d := time.Until(t)
		if d < 0 {
			return 0, true
		}
		return d, true
	}
	return 0, false
}

// ParseRetryAfter parses a Retry-After header value: either whole seconds or
// an HTTP date. It returns zero for an empty, negative, past or unparseable
// value.
func ParseRetryAfter(v string) time.Duration {
	d, _ := ParseRetryAfterOK(v)
	return d
}

// IsTransient reports whether a transport error is likely to clear on its
// own: a refused or reset connection, an unexpected EOF, a closed connection,
// or a network timeout.
//
// Because context.DeadlineExceeded implements net.Error with Timeout() == true,
// IsTransient returns true for it; callers must check ctx.Err() != nil first so
// caller-side request deadlines are not classified as transient upstream errors.
func IsTransient(err error) bool {
	for _, target := range []error{
		syscall.ECONNREFUSED, syscall.ECONNRESET,
		io.EOF, io.ErrUnexpectedEOF, net.ErrClosed,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}
