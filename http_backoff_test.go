package allora

import (
	"context"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/brynbellomy/go-utils/errors"
	"github.com/stretchr/testify/require"

	"github.com/allora-network/allora-sdk-go/internal/backoff"
)

func testBackoff(rt http.RoundTripper) *BackoffTransport {
	return &BackoffTransport{
		roundTripper: rt,
		baseDelay:    time.Millisecond,
		maxDelay:     5 * time.Millisecond,
		jitterFrac:   0,
		maxAttempts:  3,
	}
}

func TestBackoffRetries503ThenSucceeds(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if n < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	client := &http.Client{Transport: testBackoff(http.DefaultTransport)}
	resp, err := client.Get(srv.URL)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, int32(3), hits.Load())
}

func TestBackoffRetries429(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if n == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := &http.Client{Transport: testBackoff(http.DefaultTransport)}
	resp, err := client.Get(srv.URL)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, int32(2), hits.Load())
}

func TestBackoffNoRetryOnCallerStatuses(t *testing.T) {
	for _, code := range []int{
		http.StatusBadRequest,
		http.StatusUnauthorized,
		http.StatusPaymentRequired,
		http.StatusNotFound,
	} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(code)
			}))
			defer srv.Close()

			client := &http.Client{Transport: testBackoff(http.DefaultTransport)}
			resp, err := client.Get(srv.URL)
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, code, resp.StatusCode)
			require.Equal(t, int32(1), hits.Load())
		})
	}
}

func TestBackoffNoRetryNonIdempotent(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	client := &http.Client{Transport: testBackoff(http.DefaultTransport)}
	resp, err := client.Post(srv.URL, "text/plain", strings.NewReader("body"))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	require.Equal(t, int32(1), hits.Load())
}

func TestBackoffRespectsContextCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	bt := testBackoff(http.DefaultTransport)
	bt.baseDelay = 50 * time.Millisecond
	bt.maxDelay = 50 * time.Millisecond
	client := &http.Client{Transport: bt}

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	require.NoError(t, err)

	go func() {
		time.Sleep(5 * time.Millisecond)
		cancel()
	}()

	_, err = client.Do(req)
	require.ErrorIs(t, err, context.Canceled)
}

func TestBackoffReturnsLastResponseAfterMaxAttempts(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("down"))
	}))
	defer srv.Close()

	client := &http.Client{Transport: testBackoff(http.DefaultTransport)}
	resp, err := client.Get(srv.URL)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, "down", string(body))
	require.Equal(t, int32(3), hits.Load())
}

func TestClassifyTransportError(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "http://example.invalid", nil)
	require.NoError(t, err)
	require.Nil(t, classifyTransportError(req, nil))

	classified := classifyTransportError(req, io.EOF)
	require.True(t, errors.IsRetryable(classified))
	require.Equal(t, errors.FaultUpstream, errors.GetFault(classified))

	classified = classifyTransportError(req, syscall.ECONNREFUSED)
	require.True(t, errors.IsRetryable(classified))

	classified = classifyTransportError(req, syscall.ECONNRESET)
	require.True(t, errors.IsRetryable(classified))

	classified = classifyTransportError(req, errors.New("Get \"foo://x\": unsupported protocol scheme \"foo\""))
	require.False(t, errors.IsRetryable(classified))
	require.Equal(t, errors.FaultCaller, errors.GetFault(classified))

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	reqCanceled := req.Clone(canceled)
	classified = classifyTransportError(reqCanceled, context.Canceled)
	require.False(t, errors.IsRetryable(classified))
	require.Equal(t, errors.FaultCaller, errors.GetFault(classified),
		"caller cancel must not be attributed FaultUpstream")
}

func TestBackoffDefaultsAreHTTPRetryPolicy(t *testing.T) {
	require.Equal(t, backoff.HTTPRetryPolicy, backoff.Policy{
		Base:       defaultBaseDelay,
		Max:        defaultMaxDelay,
		JitterFrac: defaultJitterFrac,
	})
	bt, ok := NewBackoffTransport(nil).(*BackoffTransport)
	require.True(t, ok)
	require.Equal(t, defaultBaseDelay, bt.baseDelay)
	require.Equal(t, defaultMaxDelay, bt.maxDelay)
	require.Equal(t, defaultJitterFrac, bt.jitterFrac)
	require.Equal(t, defaultMaxAttempts, bt.maxAttempts)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestBackoffWithInvalidJitterFracPreservesNominalDelay(t *testing.T) {
	for _, jf := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -0.5} {
		var hits atomic.Int32
		client, err := NewAPIClient("test-key",
			WithHTTPClient(&http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if hits.Add(1) == 1 {
						return &http.Response{
							StatusCode: http.StatusServiceUnavailable,
							Header:     make(http.Header),
							Body:       io.NopCloser(strings.NewReader("busy")),
							Request:    r,
						}, nil
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader("ok")),
						Request:    r,
					}, nil
				}),
			}),
			WithBackoff(20*time.Millisecond, 50*time.Millisecond, jf),
		)
		require.NoError(t, err)

		req, err := http.NewRequest(http.MethodGet, "http://example.invalid/test", nil)
		require.NoError(t, err)

		start := time.Now()
		resp, err := client.httpClient.Do(req)
		elapsed := time.Since(start)
		require.NoError(t, err)
		defer resp.Body.Close()

		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.Equal(t, int32(2), hits.Load())
		require.GreaterOrEqual(t, elapsed, 15*time.Millisecond, "jf=%v must not collapse retry delay to zero", jf)
	}
}

func TestBackoffHonorsLiteralRetryAfterZero(t *testing.T) {
	var hits atomic.Int32
	var sleeps []time.Duration
	bt := &BackoffTransport{
		roundTripper: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			hdr := make(http.Header)
			hdr.Set("Retry-After", "0")
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     hdr,
				Body:       io.NopCloser(strings.NewReader(`{"retry_after":60}`)),
				Request:    r,
			}, nil
		}),
		baseDelay:   10 * time.Second,
		maxDelay:    30 * time.Second,
		jitterFrac:  0.2,
		maxAttempts: 3,
		sleepFn: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
	}

	req, err := http.NewRequest(http.MethodGet, "http://example.invalid/429", nil)
	require.NoError(t, err)

	resp, err := (&http.Client{Transport: bt}).Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	require.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
	require.Equal(t, int32(3), hits.Load(), "must bound immediate retries by maxAttempts")
	require.Empty(t, sleeps, "literal Retry-After: 0 must skip exponential backoff and body retry_after")
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, `{"retry_after":60}`, string(body))
}

func TestBackoff429BodyRetryAfterFallback(t *testing.T) {
	t.Run("float seconds", func(t *testing.T) {
		var hits atomic.Int32
		var sleeps []time.Duration
		bt := &BackoffTransport{
			roundTripper: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if hits.Add(1) == 1 {
					return &http.Response{
						StatusCode: http.StatusTooManyRequests,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader(`{"error":"slow down","retry_after":0.05}`)),
						Request:    r,
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("ok")),
					Request:    r,
				}, nil
			}),
			baseDelay:   5 * time.Second,
			maxDelay:    30 * time.Second,
			jitterFrac:  0,
			maxAttempts: 2,
			sleepFn: func(_ context.Context, d time.Duration) error {
				sleeps = append(sleeps, d)
				return nil
			},
		}
		req, err := http.NewRequest(http.MethodGet, "http://example.invalid/429", nil)
		require.NoError(t, err)
		resp, err := (&http.Client{Transport: bt}).Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.Equal(t, int32(2), hits.Load())
		require.Equal(t, []time.Duration{50 * time.Millisecond}, sleeps)
	})

	t.Run("int zero and unparseable header", func(t *testing.T) {
		var hits atomic.Int32
		var sleeps []time.Duration
		bt := &BackoffTransport{
			roundTripper: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if hits.Add(1) == 1 {
					hdr := make(http.Header)
					hdr.Set("Retry-After", "soon")
					return &http.Response{
						StatusCode: http.StatusTooManyRequests,
						Header:     hdr,
						Body:       io.NopCloser(strings.NewReader(`{"retry_after":0}`)),
						Request:    r,
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("ok")),
					Request:    r,
				}, nil
			}),
			baseDelay:   5 * time.Second,
			maxDelay:    30 * time.Second,
			jitterFrac:  0,
			maxAttempts: 2,
			sleepFn: func(_ context.Context, d time.Duration) error {
				sleeps = append(sleeps, d)
				return nil
			},
		}
		req, err := http.NewRequest(http.MethodGet, "http://example.invalid/429", nil)
		require.NoError(t, err)
		resp, err := (&http.Client{Transport: bt}).Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.Equal(t, int32(2), hits.Load())
		require.Empty(t, sleeps)
	})

	t.Run("invalid or oversized bodies fall back to exponential backoff", func(t *testing.T) {
		oversized := `{"padding":"` + strings.Repeat("a", maxRetryAfterBodyBytes) + `","retry_after":0}`
		for _, body := range []string{`{"retry_after":-1}`, `{"retry_after":"5"}`, `{}`, oversized} {
			var hits atomic.Int32
			var sleeps []time.Duration
			bt := &BackoffTransport{
				roundTripper: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if hits.Add(1) == 1 {
						return &http.Response{
							StatusCode: http.StatusTooManyRequests,
							Header:     make(http.Header),
							Body:       io.NopCloser(strings.NewReader(body)),
							Request:    r,
						}, nil
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader("ok")),
						Request:    r,
					}, nil
				}),
				baseDelay:   20 * time.Millisecond,
				maxDelay:    50 * time.Millisecond,
				jitterFrac:  0,
				maxAttempts: 2,
				sleepFn: func(_ context.Context, d time.Duration) error {
					sleeps = append(sleeps, d)
					return nil
				},
			}
			req, err := http.NewRequest(http.MethodGet, "http://example.invalid/429", nil)
			require.NoError(t, err)
			resp, err := (&http.Client{Transport: bt}).Do(req)
			require.NoError(t, err)
			_ = resp.Body.Close()
			require.Equal(t, http.StatusOK, resp.StatusCode)
			require.Equal(t, int32(2), hits.Load())
			require.Equal(t, []time.Duration{20 * time.Millisecond}, sleeps)
		}
	})

	t.Run("overflow retry_after clamps to MaxInt64", func(t *testing.T) {
		d, ok := read429RetryAfter(context.Background(), &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Body:       io.NopCloser(strings.NewReader(`{"retry_after":1e20}`)),
		}, defaultRetryAfterReadTimeout)
		require.True(t, ok)
		require.Equal(t, time.Duration(math.MaxInt64), d)
	})
}

func TestBackoffSkipsSleepPastContextDeadline(t *testing.T) {
	t.Run("503 skips exponential sleep and preserves unread body", func(t *testing.T) {
		var hits atomic.Int32
		var slept atomic.Bool
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		deadline, ok := ctx.Deadline()
		require.True(t, ok)

		bt := &BackoffTransport{
			roundTripper: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				hits.Add(1)
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("service unavailable")),
					Request:    r,
				}, nil
			}),
			baseDelay:   500 * time.Millisecond,
			maxDelay:    time.Second,
			jitterFrac:  0,
			maxAttempts: 3,
			nowFn:       func() time.Time { return deadline.Add(-60 * time.Millisecond) },
			sleepFn: func(_ context.Context, _ time.Duration) error {
				slept.Store(true)
				return nil
			},
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.invalid/503", nil)
		require.NoError(t, err)

		resp, err := (&http.Client{Transport: bt}).Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
		require.Equal(t, int32(1), hits.Load())
		require.False(t, slept.Load(), "must not sleep when backoff reaches or exceeds deadline")
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, "service unavailable", string(body))
	})

	t.Run("429 skips body retry_after sleep and preserves restored body", func(t *testing.T) {
		var hits atomic.Int32
		var slept atomic.Bool
		const wantBody = `{"retry_after":5,"msg":"rate limited"}`
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		deadline, ok := ctx.Deadline()
		require.True(t, ok)

		bt := &BackoffTransport{
			roundTripper: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				hits.Add(1)
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(wantBody)),
					Request:    r,
				}, nil
			}),
			baseDelay:   10 * time.Millisecond,
			maxDelay:    50 * time.Millisecond,
			jitterFrac:  0,
			maxAttempts: 3,
			nowFn:       func() time.Time { return deadline.Add(-60 * time.Millisecond) },
			sleepFn: func(_ context.Context, _ time.Duration) error {
				slept.Store(true)
				return nil
			},
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.invalid/429", nil)
		require.NoError(t, err)

		resp, err := (&http.Client{Transport: bt}).Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
		require.Equal(t, int32(1), hits.Load())
		require.False(t, slept.Load())
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, wantBody, string(body))
	})

	t.Run("transient error skips sleep past deadline", func(t *testing.T) {
		var hits atomic.Int32
		var slept atomic.Bool
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		deadline, ok := ctx.Deadline()
		require.True(t, ok)

		bt := &BackoffTransport{
			roundTripper: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				hits.Add(1)
				return nil, io.EOF
			}),
			baseDelay:   500 * time.Millisecond,
			maxDelay:    time.Second,
			jitterFrac:  0,
			maxAttempts: 3,
			nowFn:       func() time.Time { return deadline.Add(-60 * time.Millisecond) },
			sleepFn: func(_ context.Context, _ time.Duration) error {
				slept.Store(true)
				return nil
			},
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.invalid/eof", nil)
		require.NoError(t, err)

		_, err = (&http.Client{Transport: bt}).Do(req)
		require.ErrorIs(t, err, io.EOF)
		require.Equal(t, int32(1), hits.Load())
		require.False(t, slept.Load())
	})

	t.Run("far-future Retry-After date does not overflow into immediate retry", func(t *testing.T) {
		var hits atomic.Int32
		var slept atomic.Bool
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		deadline, ok := ctx.Deadline()
		require.True(t, ok)

		bt := &BackoffTransport{
			roundTripper: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				hits.Add(1)
				hdr := make(http.Header)
				hdr.Set("Retry-After", "Fri, 31 Dec 9999 23:59:59 GMT")
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     hdr,
					Body:       io.NopCloser(strings.NewReader("far future")),
					Request:    r,
				}, nil
			}),
			baseDelay:   time.Millisecond,
			maxDelay:    5 * time.Millisecond,
			jitterFrac:  0.5,
			maxAttempts: 3,
			nowFn:       func() time.Time { return deadline.Add(-100 * time.Millisecond) },
			sleepFn: func(_ context.Context, _ time.Duration) error {
				slept.Store(true)
				return nil
			},
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.invalid/future", nil)
		require.NoError(t, err)

		resp, err := (&http.Client{Transport: bt}).Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
		require.Equal(t, int32(1), hits.Load())
		require.False(t, slept.Load())
	})

	t.Run("exact deadline boundary skips sleep", func(t *testing.T) {
		var hits atomic.Int32
		var slept atomic.Bool
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		deadline, ok := ctx.Deadline()
		require.True(t, ok)

		bt := &BackoffTransport{
			roundTripper: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				hits.Add(1)
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("busy")),
					Request:    r,
				}, nil
			}),
			baseDelay:   50 * time.Millisecond,
			maxDelay:    50 * time.Millisecond,
			jitterFrac:  0,
			maxAttempts: 3,
			nowFn:       func() time.Time { return deadline.Add(-50 * time.Millisecond) },
			sleepFn: func(_ context.Context, _ time.Duration) error {
				slept.Store(true)
				return nil
			},
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.invalid/boundary", nil)
		require.NoError(t, err)

		resp, err := (&http.Client{Transport: bt}).Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
		require.Equal(t, int32(1), hits.Load())
		require.False(t, slept.Load())
	})

	t.Run("sleep strictly before deadline still retries", func(t *testing.T) {
		var hits atomic.Int32
		var sleeps []time.Duration
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		deadline, ok := ctx.Deadline()
		require.True(t, ok)

		bt := &BackoffTransport{
			roundTripper: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if hits.Add(1) == 1 {
					return &http.Response{
						StatusCode: http.StatusServiceUnavailable,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader("busy")),
						Request:    r,
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("ok")),
					Request:    r,
				}, nil
			}),
			baseDelay:   15 * time.Millisecond,
			maxDelay:    50 * time.Millisecond,
			jitterFrac:  0,
			maxAttempts: 2,
			nowFn:       func() time.Time { return deadline.Add(-500 * time.Millisecond) },
			sleepFn: func(_ context.Context, d time.Duration) error {
				sleeps = append(sleeps, d)
				return nil
			},
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.invalid/ok", nil)
		require.NoError(t, err)

		resp, err := (&http.Client{Transport: bt}).Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.Equal(t, int32(2), hits.Load())
		require.Equal(t, []time.Duration{15 * time.Millisecond}, sleeps)
	})

	t.Run("real clock skips large backoff past deadline", func(t *testing.T) {
		var hits atomic.Int32
		bt := &BackoffTransport{
			roundTripper: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				hits.Add(1)
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("busy")),
					Request:    r,
				}, nil
			}),
			baseDelay:   30 * time.Second,
			maxDelay:    30 * time.Second,
			jitterFrac:  0,
			maxAttempts: 3,
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.invalid/real-clock", nil)
		require.NoError(t, err)

		start := time.Now()
		resp, err := (&http.Client{Transport: bt}).Do(req)
		elapsed := time.Since(start)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
		require.Equal(t, int32(1), hits.Load())
		require.Less(t, elapsed, 2*time.Second)
	})
}

func TestSleepWithContext(t *testing.T) {
	t.Run("completes after timer expiry", func(t *testing.T) {
		require.NoError(t, sleepWithContext(context.Background(), time.Millisecond))
	})

	t.Run("aborts on context cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		require.ErrorIs(t, sleepWithContext(ctx, 10*time.Second), context.Canceled)
		require.ErrorIs(t, sleepWithContext(ctx, 0), context.Canceled)
	})
}

type stalledReadCloser struct {
	partial     []byte
	offset      int
	readBlocked chan struct{}
	blockOnce   sync.Once
	closed      chan struct{}
	closeOnce   sync.Once
	closeCalls  atomic.Int32
}

func newStalledReadCloser(partial string) *stalledReadCloser {
	return &stalledReadCloser{
		partial:     []byte(partial),
		readBlocked: make(chan struct{}),
		closed:      make(chan struct{}),
	}
}

func (s *stalledReadCloser) Read(p []byte) (int, error) {
	if s.offset < len(s.partial) {
		n := copy(p, s.partial[s.offset:])
		s.offset += n
		return n, nil
	}
	s.blockOnce.Do(func() { close(s.readBlocked) })
	<-s.closed
	return 0, io.ErrClosedPipe
}

func (s *stalledReadCloser) Close() error {
	s.closeCalls.Add(1)
	s.closeOnce.Do(func() { close(s.closed) })
	return nil
}

func TestBackoff429StalledBodyReadTimeout(t *testing.T) {
	t.Run("stalled partial JSON times out, closes body, and retries", func(t *testing.T) {
		var hits atomic.Int32
		stalled := newStalledReadCloser(`{"retry_after":`)
		bt := &BackoffTransport{
			roundTripper: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if hits.Add(1) == 1 {
					return &http.Response{
						StatusCode: http.StatusTooManyRequests,
						Header:     make(http.Header),
						Body:       stalled,
						Request:    r,
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("ok")),
					Request:    r,
				}, nil
			}),
			baseDelay:             5 * time.Millisecond,
			maxDelay:              10 * time.Millisecond,
			jitterFrac:            0,
			maxAttempts:           2,
			retryAfterReadTimeout: 20 * time.Millisecond,
		}

		req, err := http.NewRequest(http.MethodGet, "http://example.invalid/429", nil)
		require.NoError(t, err)

		start := time.Now()
		resp, err := (&http.Client{Transport: bt}).Do(req)
		elapsed := time.Since(start)
		require.NoError(t, err)
		defer resp.Body.Close()

		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.Equal(t, int32(2), hits.Load())
		require.Equal(t, int32(1), stalled.closeCalls.Load())
		require.Less(t, elapsed, 2*time.Second)

		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, "ok", string(body))
	})

	t.Run("stalled partial JSON aborts promptly on context cancel", func(t *testing.T) {
		var hits atomic.Int32
		stalled := newStalledReadCloser(`{"retry_after":`)
		bt := &BackoffTransport{
			roundTripper: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				hits.Add(1)
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     make(http.Header),
					Body:       stalled,
					Request:    r,
				}, nil
			}),
			baseDelay:             time.Second,
			maxDelay:              time.Second,
			jitterFrac:            0,
			maxAttempts:           3,
			retryAfterReadTimeout: 5 * time.Second,
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			<-stalled.readBlocked
			cancel()
		}()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.invalid/429", nil)
		require.NoError(t, err)

		_, err = (&http.Client{Transport: bt}).Do(req)
		require.ErrorIs(t, err, context.Canceled)
		require.Equal(t, int32(1), hits.Load())
		require.Equal(t, int32(1), stalled.closeCalls.Load())
	})

	t.Run("stalled body returning response past deadline preserves partial prefix and does not hang", func(t *testing.T) {
		var hits atomic.Int32
		const partial = `{"retry_after":`
		stalled := newStalledReadCloser(partial)
		bt := &BackoffTransport{
			roundTripper: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				hits.Add(1)
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     make(http.Header),
					Body:       stalled,
					Request:    r,
				}, nil
			}),
			baseDelay:             30 * time.Second,
			maxDelay:              30 * time.Second,
			jitterFrac:            0,
			maxAttempts:           2,
			retryAfterReadTimeout: 20 * time.Millisecond,
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.invalid/429", nil)
		require.NoError(t, err)

		resp, err := (&http.Client{Transport: bt}).Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()

		require.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
		require.Equal(t, int32(1), hits.Load())
		body, readErr := io.ReadAll(resp.Body)
		require.ErrorIs(t, readErr, io.ErrClosedPipe)
		require.Equal(t, partial, string(body))
		require.NoError(t, resp.Body.Close())
		require.Equal(t, int32(1), stalled.closeCalls.Load())
	})
}
