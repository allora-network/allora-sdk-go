package backoff

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net"
	"net/http"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The oracles below are verbatim copies of the code this package replaced, so
// the equivalence tests compare against the old behaviour, not a restatement.

// oldPoolExpDelay is ClientPoolManager.ExpDelay before this package existed,
// with rand.Float64() replaced by r.
func oldPoolExpDelay(baseDelay, maxDelay time.Duration, jitterFrac float64, attempt int, r float64) time.Duration {
	d := float64(baseDelay) * math.Pow(2, float64(attempt))
	if d > float64(maxDelay) {
		d = float64(maxDelay)
	}
	jitter := d * jitterFrac * (2*r - 1)
	return time.Duration(d + jitter)
}

// oldPoolPenalty is the delay part of ClientPoolManager.computeAndSetBackoff,
// with rand.Float64() replaced by r.
func oldPoolPenalty(base, maxDelay time.Duration, jitterFrac float64, fails int, r float64) time.Duration {
	if fails > 30 {
		fails = 30
	}
	delay := min(base*time.Duration(1<<fails), maxDelay)
	jitter := float64(delay) * jitterFrac * (2*r - 1)
	return time.Duration(float64(delay) + jitter)
}

// oldTransportSleep is the exponential sleep of BackoffTransport.RoundTrip
// before retry number attempt (0-based), with rand.Float64() replaced by r.
// It assumes the transport already replaced non-positive settings by defaults.
func oldTransportSleep(baseDelay, maxDelay time.Duration, jitterFrac float64, attempt int, r float64) time.Duration {
	nextDelay := baseDelay
	for i := 0; i < attempt; i++ {
		nextDelay *= 2
		if nextDelay > maxDelay {
			nextDelay = maxDelay
		}
	}
	sleep := nextDelay
	if jitterFrac > 0 {
		jf := (r*2 - 1) * jitterFrac
		factor := math.Max(0, 1+jf)
		sleep = time.Duration(float64(sleep) * factor)
	}
	if sleep > maxDelay {
		sleep = maxDelay
	}
	return sleep
}

// oldTransportServerSleep is the honorServerDelay branch of
// BackoffTransport.RoundTrip: jitter on Retry-After, no Max limit.
func oldTransportServerSleep(retryAfter time.Duration, jitterFrac float64, r float64) time.Duration {
	sleep := retryAfter
	if jitterFrac > 0 {
		jf := (r*2 - 1) * jitterFrac
		factor := math.Max(0, 1+jf)
		sleep = time.Duration(float64(sleep) * factor)
	}
	return sleep
}

// draws covers the jitter edges, the midpoint and a fixed random sample.
func draws(n int) []float64 {
	out := []float64{0, 0.25, 0.5, 0.75, math.Nextafter(1, 0)}
	rng := rand.New(rand.NewSource(1))
	for len(out) < n {
		out = append(out, rng.Float64())
	}
	return out
}

func TestPolicyDefaultsMatchFormerConstants(t *testing.T) {
	require.Equal(t, Policy{Base: 100 * time.Millisecond, Max: 30 * time.Second, JitterFrac: 0.1}, FailoverPolicy)
	require.Equal(t, Policy{Base: time.Second, Max: 30 * time.Second, JitterFrac: 0.1}, HTTPRetryPolicy)
}

func TestExpTable(t *testing.T) {
	p := Policy{Base: 100 * time.Millisecond, Max: 30 * time.Second}
	cases := []struct {
		n    int
		want time.Duration
	}{
		{0, 100 * time.Millisecond},
		{1, 200 * time.Millisecond},
		{2, 400 * time.Millisecond},
		{8, 25600 * time.Millisecond},
		{9, 30 * time.Second},
		{30, 30 * time.Second},
		{1 << 20, 30 * time.Second},
		{-1, 50 * time.Millisecond},
	}
	for _, tc := range cases {
		require.Equal(t, tc.want, p.Exp(tc.n), "n=%d", tc.n)
	}
	require.Equal(t, 30*time.Second, Policy{Base: time.Minute, Max: 30 * time.Second}.Exp(0),
		"Exp limits a Base above Max")
}

// TestCappedDelayMatchesOldTransport pins BackoffTransport's exponential
// sleeps bit for bit, including JitterFrac 0, JitterFrac above 1 (factor
// clamped at 0) and Base above Max.
func TestCappedDelayMatchesOldTransport(t *testing.T) {
	policies := []Policy{
		HTTPRetryPolicy,
		{Base: time.Millisecond, Max: 5 * time.Millisecond, JitterFrac: 0},
		{Base: 50 * time.Millisecond, Max: 50 * time.Millisecond, JitterFrac: 0.1},
		{Base: 333 * time.Millisecond, Max: 7 * time.Second, JitterFrac: 0.37},
		{Base: 2 * time.Second, Max: time.Second, JitterFrac: 0.1},
		{Base: 10 * time.Millisecond, Max: time.Second, JitterFrac: 1.5},
	}
	for _, p := range policies {
		for attempt := 0; attempt < 12; attempt++ {
			for _, r := range draws(2000) {
				want := oldTransportSleep(p.Base, p.Max, p.JitterFrac, attempt, r)
				got := p.cappedDelay(attempt, r)
				require.Equal(t, want, got, "policy=%+v attempt=%d r=%v", p, attempt, r)
			}
		}
	}
}

func TestJitterMatchesOldServerDelay(t *testing.T) {
	for _, frac := range []float64{0, 0.1, 0.5, 2} {
		p := Policy{JitterFrac: frac}
		for _, d := range []time.Duration{0, time.Second, 7 * time.Second, 90 * time.Second} {
			for _, r := range draws(2000) {
				require.Equal(t, oldTransportServerSleep(d, frac, r), p.jitter(float64(d), r),
					"frac=%v d=%s r=%v", frac, d, r)
			}
		}
	}
}

// TestDelayMatchesOldPoolExpDelay pins ClientPoolManager.ExpDelay. The old
// code added the jitter (d + d*f*(2r-1)) and the shared code multiplies
// (d * (1 + (2r-1)*f)). The two round differently in rare cases, by at most
// 1ns; the nominal delay, the cap and the jitter band are the same.
func TestDelayMatchesOldPoolExpDelay(t *testing.T) {
	p := FailoverPolicy
	var samples, off int
	for attempt := -2; attempt < 40; attempt++ {
		for _, r := range draws(5000) {
			want := oldPoolExpDelay(p.Base, p.Max, p.JitterFrac, attempt, r)
			got := p.delay(attempt, r)
			samples++
			if got != want {
				off++
				require.InDelta(t, int64(want), int64(got), 1, "attempt=%d r=%v", attempt, r)
			}
		}
		// The midpoint draw has no jitter, so it must match exactly.
		require.Equal(t, oldPoolExpDelay(p.Base, p.Max, p.JitterFrac, attempt, 0.5), p.delay(attempt, 0.5))
	}
	t.Logf("%d of %d draws differ by 1ns", off, samples)
}

// TestDelayMatchesOldPoolPenalty pins computeAndSetBackoff's delay for every
// input where the old integer product did not overflow.
func TestDelayMatchesOldPoolPenalty(t *testing.T) {
	maxDelay := FailoverPolicy.Max
	var samples, off int
	for _, base := range []time.Duration{
		0, -time.Millisecond, time.Nanosecond, 100 * time.Millisecond,
		1234567 * time.Nanosecond, 3 * time.Second, 33 * time.Second,
	} {
		for fails := 0; fails <= 40; fails++ {
			eff := min(fails, 30)
			if base > 0 && base > math.MaxInt64>>eff {
				continue // old product overflowed; see TestDelaySaturatesWhereOldPenaltyOverflowed
			}
			p := Policy{Base: base, Max: maxDelay, JitterFrac: FailoverPolicy.JitterFrac}
			for _, r := range draws(500) {
				want := oldPoolPenalty(base, maxDelay, p.JitterFrac, fails, r)
				got := p.delay(min(fails, 30), r) // as computeAndSetBackoff calls it
				samples++
				if got != want {
					off++
					require.InDelta(t, int64(want), int64(got), 1, "base=%s fails=%d r=%v", base, fails, r)
				}
			}
		}
	}
	t.Logf("%d of %d draws differ by 1ns", off, samples)
}

// TestDelaySaturatesWhereOldPenaltyOverflowed documents the one intended
// change: the old penalty computed base * 2^fails in int64 and wrapped for a
// large base after many failures (8.6s and up at 30 failures), giving a
// negative delay, so a persistently failing endpoint got no penalty at all.
// The shared code saturates at Max.
func TestDelaySaturatesWhereOldPenaltyOverflowed(t *testing.T) {
	base := 12800 * time.Millisecond // ExpDelay(7) nominal
	old := oldPoolPenalty(base, FailoverPolicy.Max, 0.1, 30, 0.5)
	require.Negative(t, old, "the old code wraps around here")

	p := Policy{Base: base, Max: FailoverPolicy.Max, JitterFrac: 0.1}
	require.Equal(t, FailoverPolicy.Max, p.delay(30, 0.5))
}

func TestPublicDelaysStayInBand(t *testing.T) {
	p := FailoverPolicy
	for i := 0; i < 1000; i++ {
		d := p.Delay(9)
		require.GreaterOrEqual(t, d, time.Duration(float64(p.Max)*0.9))
		require.LessOrEqual(t, d, time.Duration(float64(p.Max)*1.1), "Delay may exceed Max by the jitter")
		c := HTTPRetryPolicy.CappedDelay(9)
		require.LessOrEqual(t, c, HTTPRetryPolicy.Max, "CappedDelay never exceeds Max")
	}
}

func TestRetryableStatusTable(t *testing.T) {
	want := map[int]bool{http.StatusRequestTimeout: true, http.StatusTooManyRequests: true}
	for code := 100; code <= 599; code++ {
		require.Equal(t, want[code] || (code >= 500 && code <= 599), RetryableStatus(code), "status %d", code)
	}
	require.True(t, RetryableStatus(500), "status 500")
	require.True(t, RetryableStatus(599), "status 599")
	for _, code := range []int{-1, 0, 99, 400, 401, 402, 403, 404, 409, 422, 600, 601, 999} {
		require.False(t, RetryableStatus(code), "status %d", code)
	}
}

func TestParseRetryAfter(t *testing.T) {
	pastDate := time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)
	maxSecs := math.MaxInt64 / int64(time.Second)
	cases := []struct {
		in     string
		want   time.Duration
		wantOK bool
	}{
		{"", 0, false},
		{"   ", 0, false},
		{"0", 0, true},
		{" 0 ", 0, true},
		{"7", 7 * time.Second, true},
		{" 12 ", 12 * time.Second, true},
		{"-0", 0, false},
		{"-3", 0, false},
		{"-5", 0, false},
		{"-9999999999999999999", 0, false},
		{"1.5", 0, false},
		{"soon", 0, false},
		{pastDate, 0, true},
		{fmt.Sprintf("%d", maxSecs), time.Duration(maxSecs) * time.Second, true},
		{fmt.Sprintf("%d", maxSecs+1), time.Duration(math.MaxInt64), true},
		{"9999999999999999999", time.Duration(math.MaxInt64), true},
		{"Fri, 31 Dec 9999 23:59:59 GMT", time.Duration(math.MaxInt64), true},
	}
	for _, tc := range cases {
		got, ok := ParseRetryAfterOK(tc.in)
		require.Equal(t, tc.wantOK, ok, "ParseRetryAfterOK ok in=%q", tc.in)
		require.Equal(t, tc.want, got, "ParseRetryAfterOK dur in=%q", tc.in)
		require.Equal(t, tc.want, ParseRetryAfter(tc.in), "ParseRetryAfter in=%q", tc.in)
	}
	future, ok := ParseRetryAfterOK(time.Now().Add(90 * time.Second).UTC().Format(http.TimeFormat))
	require.True(t, ok)
	require.Greater(t, future, 80*time.Second)
	require.LessOrEqual(t, future, 90*time.Second)

	// Composition check: far-future Retry-After passed to Policy.Jitter must not overflow negative.
	farFuture, ok := ParseRetryAfterOK("Fri, 31 Dec 9999 23:59:59 GMT")
	require.True(t, ok)
	require.GreaterOrEqual(t, Policy{JitterFrac: 0.5}.Jitter(farFuture), time.Duration(math.MaxInt64/2))
}

type timeoutErr struct{ timeout bool }

func (e timeoutErr) Error() string   { return "net" }
func (e timeoutErr) Timeout() bool   { return e.timeout }
func (e timeoutErr) Temporary() bool { return false }

func TestIsTransientTable(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{syscall.ECONNREFUSED, true},
		{syscall.ECONNRESET, true},
		{io.EOF, true},
		{io.ErrUnexpectedEOF, true},
		{net.ErrClosed, true},
		{fmt.Errorf("dial: %w", syscall.ECONNREFUSED), true},
		{&net.OpError{Op: "read", Err: syscall.ECONNRESET}, true},
		{timeoutErr{timeout: true}, true},
		{timeoutErr{timeout: false}, false},
		{os.ErrDeadlineExceeded, true},
		{context.Canceled, false},
		{context.DeadlineExceeded, true}, // context.DeadlineExceeded is a net.Error with Timeout() true
		{errors.New("unsupported protocol scheme"), false},
		{syscall.EHOSTUNREACH, false},
	}
	for _, tc := range cases {
		require.Equal(t, tc.want, IsTransient(tc.err), "err=%v", tc.err)
	}
}

func TestExpAndJitterSaturateNearMaxDuration(t *testing.T) {
	pMax := Policy{Base: 100 * time.Millisecond, Max: time.Duration(math.MaxInt64)}
	require.Equal(t, time.Duration(math.MaxInt64), pMax.Exp(100))
	require.Equal(t, time.Duration(math.MaxInt64), Policy{Base: time.Duration(math.MaxInt64), Max: time.Duration(math.MaxInt64)}.Exp(0))

	pNearMax := Policy{Base: 100 * time.Millisecond, Max: time.Duration(math.MaxInt64 - 1)}
	require.Equal(t, time.Duration(math.MaxInt64-1), pNearMax.Exp(100))

	pJitter := Policy{Base: time.Duration(math.MaxInt64), Max: time.Duration(math.MaxInt64), JitterFrac: 0.5}
	for _, r := range []float64{0, 0.25, 0.5, 0.75, math.Nextafter(1, 0)} {
		for _, d := range []time.Duration{time.Duration(math.MaxInt64), time.Duration(math.MaxInt64 - 1)} {
			got := pJitter.jitter(float64(d), r)
			require.GreaterOrEqual(t, got, time.Duration(math.MaxInt64/2), "d=%d r=%v", d, r)
		}
		require.GreaterOrEqual(t, pJitter.delay(100, r), time.Duration(math.MaxInt64/2), "delay r=%v", r)
		require.GreaterOrEqual(t, pJitter.cappedDelay(100, r), time.Duration(math.MaxInt64/2), "cappedDelay r=%v", r)
	}
	require.Equal(t, time.Duration(math.MaxInt64), pJitter.jitter(float64(math.MaxInt64), 0.5))
	require.Equal(t, time.Duration(math.MaxInt64), pJitter.jitter(float64(math.MaxInt64), 0.99))
	require.Equal(t, time.Duration(math.MaxInt64), Policy{JitterFrac: 0}.jitter(float64(math.MaxInt64-1), 0.5))

	for i := 0; i < 100; i++ {
		require.GreaterOrEqual(t, pJitter.Jitter(time.Duration(math.MaxInt64)), time.Duration(math.MaxInt64/2))
		require.GreaterOrEqual(t, pJitter.Jitter(time.Duration(math.MaxInt64-1)), time.Duration(math.MaxInt64/2))
		require.GreaterOrEqual(t, pJitter.Delay(100), time.Duration(math.MaxInt64/2))
		require.GreaterOrEqual(t, pJitter.CappedDelay(100), time.Duration(math.MaxInt64/2))
	}

	require.Equal(t, time.Duration(0), pJitter.jitter(math.NaN(), 0.5))
	require.Equal(t, time.Duration(math.MaxInt64), pJitter.jitter(math.Inf(1), 0.5))
}

func TestZeroJitterDoesNotConsumeRNG(t *testing.T) {
	orig := randFloat64
	defer func() { randFloat64 = orig }()

	rng := rand.New(rand.NewSource(42))
	ref := rand.New(rand.NewSource(42))
	var draws int
	randFloat64 = func() float64 {
		draws++
		return rng.Float64()
	}

	pZero := Policy{Base: 100 * time.Millisecond, Max: 30 * time.Second, JitterFrac: 0}
	for _, n := range []int{-1, 0, 1, 5, 20} {
		require.Equal(t, pZero.Exp(n), pZero.Delay(n), "Delay n=%d", n)
		require.Equal(t, pZero.Exp(n), pZero.CappedDelay(n), "CappedDelay n=%d", n)
	}
	require.Equal(t, time.Second, Policy{Base: 2 * time.Second, Max: time.Second, JitterFrac: 0}.CappedDelay(0))
	require.Equal(t, time.Duration(math.MaxInt64-1), pZero.Jitter(time.Duration(math.MaxInt64-1)))
	require.Zero(t, draws, "zero-jitter path must not draw from RNG")
	require.Equal(t, ref.Float64(), rng.Float64(), "RNG sequence must remain unperturbed")

	pActive := Policy{Base: 100 * time.Millisecond, Max: 30 * time.Second, JitterFrac: 0.1}
	_ = pActive.Delay(1)
	_ = pActive.CappedDelay(1)
	_ = pActive.Jitter(time.Second)
	require.Equal(t, 3, draws, "non-zero JitterFrac must draw once per call")
}

func TestInvalidJitterFracNormalizedToZero(t *testing.T) {
	orig := randFloat64
	defer func() { randFloat64 = orig }()
	var draws int
	randFloat64 = func() float64 {
		draws++
		return 0.25
	}

	for _, jf := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -0.5, math.Copysign(0, -1)} {
		p := Policy{Base: 100 * time.Millisecond, Max: 30 * time.Second, JitterFrac: jf}
		require.Equal(t, 200*time.Millisecond, p.Delay(1), "jf=%v", jf)
		require.Equal(t, 200*time.Millisecond, p.CappedDelay(1), "jf=%v", jf)
		require.Equal(t, 5*time.Second, p.Jitter(5*time.Second), "jf=%v", jf)
		require.Equal(t, 200*time.Millisecond, p.delay(1, 0), "jf=%v", jf)
		require.Equal(t, 200*time.Millisecond, p.cappedDelay(1, 0), "jf=%v", jf)
		require.Equal(t, 5*time.Second, p.jitter(float64(5*time.Second), 0), "jf=%v", jf)
	}
	require.Zero(t, draws, "invalid JitterFrac must not draw from RNG")
}
