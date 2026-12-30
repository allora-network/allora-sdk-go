package allora

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"syscall"

	"github.com/brynbellomy/go-utils/errors"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testClient(t *testing.T, gatewayURL, dataURL string, opts ...APIClientOption) *apiClient {
	t.Helper()
	base := []APIClientOption{
		WithBaseURL(gatewayURL),
		WithDataBaseURL(dataURL),
		WithNetwork(NetworkTestnet),
	}
	base = append(base, opts...)
	client, err := NewAPIClient("forge_sk_test", base...)
	require.NoError(t, err)
	return client
}

func TestNewAPIClientDefaultsAndOverrides(t *testing.T) {
	// No built-in fallback key: an empty or blank key is rejected outright.
	for _, key := range []string{"", "   ", "\t\n"} {
		_, err := NewAPIClient(key)
		require.Error(t, err, "key %q", key)
		require.Contains(t, err.Error(), "ALLORA_API_KEY", "key %q", key)
	}

	// Prefix is no longer validated client-side; server decides.
	client, err := NewAPIClient("UP-deadbeef")
	require.NoError(t, err)
	require.Equal(t, "UP-deadbeef", client.apiKey)

	client, err = NewAPIClient("forge_sk_test")
	require.NoError(t, err)
	require.Equal(t, DefaultAPIBaseURL, client.url)
	require.Equal(t, DefaultDataAPIBaseURL, client.dataURL)
	require.Equal(t, "https://forge-data.allora.network/api", DefaultDataAPIBaseURL)
	require.Equal(t, NetworkMainnet, client.network)

	client, err = NewAPIClient("forge_sk_test",
		WithBaseURL("http://gateway.example"),
		WithDataBaseURL("http://data.example/api"),
		WithNetwork(NetworkTestnet),
	)
	require.NoError(t, err)
	require.Equal(t, NetworkTestnet, client.network)
	require.Equal(t, "http://gateway.example", client.url)
	require.Equal(t, "http://data.example/api", client.dataURL)

	_, err = NewAPIClient("forge_sk_test", WithNetwork(Network("bogus")))
	require.Error(t, err)
	require.Contains(t, err.Error(), "unsupported network")
}

func TestWithHTTPClientAndTimeout(t *testing.T) {
	hc := &http.Client{Timeout: 5 * time.Second}
	client, err := NewAPIClient("k", WithHTTPClient(hc), WithTimeout(2*time.Second))
	require.NoError(t, err)
	require.NotSame(t, hc, client.httpClient, "WithHTTPClient must copy so the caller's client is not mutated")
	require.Equal(t, 2*time.Second, client.httpClient.Timeout)
	require.Equal(t, 5*time.Second, hc.Timeout, "caller Timeout must stay untouched")
	require.NotNil(t, client.httpClient.CheckRedirect)
	require.Nil(t, hc.CheckRedirect, "caller CheckRedirect must stay untouched")
}

func TestWithHTTPClientPreservesEarlierTimeoutAndBackoff(t *testing.T) {
	// Natural order: timeout/backoff first, then a bare client with unset fields.
	client, err := NewAPIClient("k",
		WithTimeout(2*time.Second),
		WithDefaultBackoff(),
		WithHTTPClient(&http.Client{}), // Timeout=0, Transport=nil
	)
	require.NoError(t, err)
	require.Equal(t, 2*time.Second, client.httpClient.Timeout)
	_, ok := client.httpClient.Transport.(*BackoffTransport)
	require.True(t, ok, "earlier WithDefaultBackoff must survive a later WithHTTPClient with nil Transport")
}

func TestWithHTTPClientCustomTransportReplacesEarlierBackoff(t *testing.T) {
	mine := http.DefaultTransport
	client, err := NewAPIClient("k",
		WithDefaultBackoff(),
		WithHTTPClient(&http.Client{Transport: mine}),
	)
	require.NoError(t, err)
	require.Same(t, mine, client.httpClient.Transport,
		"caller-supplied Transport replaces the SDK stack (backoff discarded)")

	// Prefer WithHTTPClient before WithDefaultBackoff when both are needed.
	client, err = NewAPIClient("k",
		WithHTTPClient(&http.Client{Transport: mine}),
		WithDefaultBackoff(),
	)
	require.NoError(t, err)
	bt, ok := client.httpClient.Transport.(*BackoffTransport)
	require.True(t, ok)
	require.Same(t, mine, bt.roundTripper)
}

func TestHTTP404MatchesErrNotFoundKind(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"missing"}`))
	}))
	defer srv.Close()

	client := testClient(t, srv.URL, "http://data.example/api")
	_, err := client.GetNetworkInference(context.Background(), 1)
	require.Error(t, err)
	require.ErrorIs(t, err, errors.ErrNotFound)
	require.NotErrorIs(t, err, ErrTopicNotFound)
	require.Equal(t, http.StatusNotFound, errors.GetStatusCode(err))
	require.Equal(t, errors.FaultCaller, errors.GetFault(err))
}

func TestDoJSONKeepsTransportNonRetryableVeto(t *testing.T) {
	// Simulate a transport that already classified NonRetryable (idempotency veto).
	inner := classifyTransportError(
		mustRequest(t, http.MethodPost, "http://example.invalid"),
		syscall.ECONNRESET,
	)
	vetoed := errors.WithMetadata(inner, errors.NonRetryable)
	require.False(t, errors.IsRetryable(vetoed))

	// doJSONWithAuth must not re-classify and flip Retryable.
	req := mustRequest(t, http.MethodPost, "http://example.invalid")
	if errors.GetRetryability(vetoed) == errors.UnknownRetryability {
		vetoed = classifyTransportError(req, vetoed)
	}
	require.False(t, errors.IsRetryable(vetoed), "second classify must not overwrite NonRetryable veto")
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testClientWithHandler(t *testing.T, h http.HandlerFunc, opts ...APIClientOption) *apiClient {
	t.Helper()
	allOpts := append([]APIClientOption{
		WithHTTPClient(&http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				h(rec, r)
				return rec.Result(), nil
			}),
		}),
	}, opts...)
	return testClient(t, "http://gateway.example", "http://data.example/api", allOpts...)
}

func mustRequest(t *testing.T, method, rawURL string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, rawURL, nil)
	require.NoError(t, err)
	return req
}

func TestGetTopicsNativeShape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/testnet/topics", r.URL.Path)
		require.Equal(t, "Bearer forge_sk_test", r.Header.Get("Authorization"))

		_ = json.NewEncoder(w).Encode(map[string]any{
			"network":   "testnet",
			"count":     1,
			"cached_at": "2026-07-14T10:40:00Z",
			"topics": []map[string]any{
				{
					"id":                       72,
					"creator":                  "allo1creator",
					"metadata":                 "BTC 5min",
					"loss_method":              "mse",
					"epoch_length":             720,
					"ground_truth_lag":         1,
					"worker_submission_window": 10,
					"created_at":               "2026-01-01T00:00:00Z",
				},
			},
		})
	}))
	defer srv.Close()

	client := testClient(t, srv.URL, "http://data.example/api")

	var got []*Topic
	for topic, err := range client.GetTopics() {
		require.NoError(t, err)
		got = append(got, topic)
	}
	require.Len(t, got, 1)
	require.Equal(t, int64(72), got[0].ID)
	require.Equal(t, "BTC 5min", got[0].Metadata)
	require.Equal(t, int64(720), got[0].EpochLength)
	require.Equal(t, "allo1creator", got[0].Creator)
}

func getTopicSingleCallHandler(paths *[]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		*paths = append(*paths, r.URL.Path)
		switch r.URL.Path {
		case "/testnet/topics":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"network": "testnet",
				"topics": []map[string]any{
					{"id": 72, "metadata": "BTC 5min", "epoch_length": 720, "loss_method": "mse"},
				},
			})
		case "/testnet/inference/72":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"topic_id": 72,
				"combined_value": []map[string]string{
					{"label_name": "y", "value": "0.00006678"},
				},
				"naive_value": []map[string]string{
					{"label_name": "y", "value": "0.00006"},
				},
				"timestamp_ms":                 1784025644244,
				"network_inference_normalized": "0.00006678",
			})
		default:
			http.NotFound(w, r)
		}
	}
}

func assertGetTopicSingleCatalogCall(t *testing.T, client *apiClient, paths *[]string) {
	t.Helper()
	topic, err := client.GetTopic(72)
	require.NoError(t, err)
	require.Equal(t, int64(72), topic.ID)
	require.Equal(t, "BTC 5min", topic.Metadata)
	require.Equal(t, int64(720), topic.EpochLength)
	require.Equal(t, "mse", topic.LossMethod)
	require.Equal(t, []string{"/testnet/topics"}, *paths, "GetTopic must make a single catalog call without fetching inference")

	inf, err := client.GetNetworkInference(context.Background(), 72)
	require.NoError(t, err)
	require.Equal(t, "0.00006678", inf.NetworkInferenceNormalized)
	require.Equal(t, []LabeledValue{{LabelName: "y", Value: "0.00006678"}}, inf.CombinedValue)
	require.Equal(t, []LabeledValue{{LabelName: "y", Value: "0.00006"}}, inf.NaiveValue)

	_, err = client.GetTopic(999)
	require.ErrorIs(t, err, ErrTopicNotFound)
}

func TestGetTopicReturnsCatalogEntryInSingleCall(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(getTopicSingleCallHandler(&paths))
	defer srv.Close()

	client := testClient(t, srv.URL, "http://data.example/api")
	assertGetTopicSingleCatalogCall(t, client, &paths)
}

func TestGetTopicSingleCallComposition(t *testing.T) {
	var paths []string
	client := testClientWithHandler(t, getTopicSingleCallHandler(&paths))
	assertGetTopicSingleCatalogCall(t, client, &paths)
}

func TestDataAPIRefusesCrossHostRedirect(t *testing.T) {
	var foreignHit bool
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		foreignHit = true
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"count":0,"results":[]}`))
	}))
	defer foreign.Close()

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "forge_sk_test", r.Header.Get("X-API-Key"))
		http.Redirect(w, r, foreign.URL+"/api/datasets/", http.StatusFound)
	}))
	defer origin.Close()

	client := testClient(t, "http://gateway.example", origin.URL+"/api")
	_, err := client.ListDatasets(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "cross-host redirect")
	require.False(t, foreignHit, "X-API-Key must not be forwarded to a foreign host")
}

func TestDataAPIAllowsSameHostRedirect(t *testing.T) {
	var finalHit bool
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery == "" {
			http.Redirect(w, r, srvURL+"/api/datasets/?redirected=1", http.StatusFound)
			return
		}
		finalHit = true
		require.Equal(t, "forge_sk_test", r.Header.Get("X-API-Key"))
		_ = json.NewEncoder(w).Encode(map[string]any{"count": 0, "results": []any{}})
	}))
	defer srv.Close()
	srvURL = srv.URL

	client := testClient(t, "http://gateway.example", srv.URL+"/api")
	page, err := client.ListDatasets(context.Background())
	require.NoError(t, err)
	require.True(t, finalHit)
	require.Equal(t, 0, page.Count)
}

func TestGetNetworkInferenceParsesFlatGatewayJSON(t *testing.T) {
	var sawQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/testnet/inference/72", r.URL.Path)
		sawQuery = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(map[string]any{
			"network":  "testnet",
			"topic_id": 72,
			"combined_value": []map[string]string{
				{"label_name": "y", "value": "0.00006678"},
			},
			"timestamp_ms":                 1784025644244,
			"network_inference":            "66781380725120668592",
			"network_inference_normalized": "0.00006678",
			"signature":                    "",
			"cached_at":                    "2026-07-14T10:40:45Z",
			"is_stale":                     false,
		})
	}))
	defer srv.Close()

	client := testClient(t, srv.URL, "http://data.example/api")

	ni, err := client.GetNetworkInference(context.Background(), 72)
	require.NoError(t, err)
	require.Empty(t, sawQuery, "unsigned inference sends no query params")
	require.Equal(t, int64(72), ni.TopicID)
	require.Equal(t, "66781380725120668592", ni.NetworkInference)
	require.WithinDuration(t, time.Date(2026, 7, 14, 10, 40, 45, 0, time.UTC), ni.CachedAt.UTC(), time.Second)
}

func TestGetNetworkInferenceMapsHTTPErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte(`{"error":"insufficient balance"}`))
	}))
	defer srv.Close()

	client := testClient(t, srv.URL, "http://data.example/api")

	_, err := client.GetNetworkInference(context.Background(), 1)
	require.Error(t, err)
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusPaymentRequired, apiErr.StatusCode)
	require.True(t, strings.Contains(apiErr.Error(), "insufficient balance"))
	require.ErrorIs(t, err, ErrInsufficientBalance)
	require.NotErrorIs(t, err, errors.ErrBadRequest)
	require.Equal(t, errors.FaultCaller, errors.GetFault(err))
	require.False(t, errors.IsRetryable(err))
}

func runGatewayStatusErrorMappingCases(t *testing.T, makeClient func(t *testing.T, h http.HandlerFunc) *apiClient) {
	t.Helper()
	sentinels := []error{ErrInsufficientBalance, ErrTopicNotFound, ErrRateLimited}
	cases := []struct {
		name      string
		status    int
		body      string
		want      error // nil: plain *APIError, no sentinel
		code      string
		retryable bool
	}{
		{"401 plain", http.StatusUnauthorized, `{"error":"missing or invalid api key"}`, nil, "", false},
		{"402", http.StatusPaymentRequired, `{"error":"insufficient balance for historical access"}`, ErrInsufficientBalance, "", false},
		{"404 no code", http.StatusNotFound, `{"error":"topic not found"}`, nil, "", false},
		{"404 no code invalid network", http.StatusNotFound, `{"error":"invalid network \"offchain\""}`, nil, "", false},
		{"404 no code invalid topic_id", http.StatusNotFound, `{"error":"invalid topic_id"}`, nil, "", false},
		{"404 topic_not_found", http.StatusNotFound, `{"error":"topic not found","code":"topic_not_found"}`, ErrTopicNotFound, "topic_not_found", false},
		{"404 network_not_enabled", http.StatusNotFound, `{"error":"network not enabled","code":"network_not_enabled"}`, nil, "network_not_enabled", false},
		{"404 invalid_network", http.StatusNotFound, `{"error":"invalid network","code":"invalid_network"}`, nil, "invalid_network", false},
		{"404 network_not_supported", http.StatusNotFound, `{"error":"network not supported","code":"network_not_supported"}`, nil, "network_not_supported", false},
		{"404 invalid_topic_id", http.StatusNotFound, `{"error":"invalid topic_id","code":"invalid_topic_id"}`, nil, "invalid_topic_id", false},
		{"429", http.StatusTooManyRequests, `{"error":"rate limit exceeded","code":"rate_limited","retry_after":3}`, ErrRateLimited, "rate_limited", true},
		{"400", http.StatusBadRequest, `{"error":"limit must be a positive integer"}`, nil, "", false},
		{"403", http.StatusForbidden, `{"error":"forbidden"}`, nil, "", false},
		{"503", http.StatusServiceUnavailable, `{"error":"inference cache not ready"}`, nil, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := makeClient(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.status == http.StatusTooManyRequests {
					w.Header().Set("Retry-After", "7")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			calls := map[string]func() error{
				"GetHistoricalInferences": func() error {
					_, err := client.GetHistoricalInferences(context.Background(), 42, HistoricalInferencesQuery{})
					return err
				},
				"GetNetworkInference": func() error {
					_, err := client.GetNetworkInference(context.Background(), 42)
					return err
				},
			}
			if tc.status != http.StatusNotFound {
				calls["GetTopics"] = func() error {
					for _, err := range client.GetTopics() {
						return err
					}
					return nil
				}
			}
			for name, call := range calls {
				err := call()
				require.Error(t, err, name)

				var apiErr *APIError
				require.ErrorAs(t, err, &apiErr, name)
				require.Equal(t, tc.status, apiErr.StatusCode, name)
				require.Equal(t, tc.code, apiErr.Code, name)
				require.Equal(t, tc.retryable, errors.IsRetryable(err), name)
				switch tc.status {
				case http.StatusNotFound:
					require.ErrorIs(t, err, errors.ErrNotFound, name)
				case http.StatusPaymentRequired:
					require.NotErrorIs(t, err, errors.ErrBadRequest, name)
				case http.StatusBadRequest:
					require.ErrorIs(t, err, errors.ErrBadRequest, name)
				}
				for _, s := range sentinels {
					require.Equal(t, s == tc.want, errors.Is(err, s), "%s: errors.Is(err, %v)", name, s)
				}

				var rlErr *RateLimitError
				if tc.status == http.StatusTooManyRequests {
					require.ErrorAs(t, err, &rlErr, name)
					require.Equal(t, 7*time.Second, rlErr.RetryAfter, name)
				} else {
					require.False(t, errors.As(err, &rlErr), name)
				}
			}
		})
	}
}

func TestGatewayStatusErrorMapping(t *testing.T) {
	runGatewayStatusErrorMappingCases(t, func(t *testing.T, h http.HandlerFunc) *apiClient {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		return testClient(t, srv.URL, "http://data.example/api")
	})
}

func TestGatewayStatusErrorMappingComposition(t *testing.T) {
	runGatewayStatusErrorMappingCases(t, func(t *testing.T, h http.HandlerFunc) *apiClient {
		return testClientWithHandler(t, h)
	})
}

func runRateLimitRetryAfterCases(t *testing.T, makeClient func(t *testing.T, h http.HandlerFunc) *apiClient) {
	t.Helper()
	cases := []struct {
		name   string
		header string
		body   string
		want   time.Duration
	}{
		{"header wins", "7", `{"error":"rate limit exceeded","retry_after":3}`, 7 * time.Second},
		{"header zero overrides body", "0", `{"error":"rate limit exceeded","retry_after":30}`, 0},
		{"past http-date overrides body", "Wed, 21 Oct 2015 07:28:00 GMT", `{"error":"rate limit exceeded","retry_after":30}`, 0},
		{"far future http-date saturates", "Fri, 31 Dec 9999 23:59:59 GMT", `{"error":"rate limit exceeded","retry_after":3}`, time.Duration(math.MaxInt64)},
		{"huge header saturates", "9223372036854775807", `{"error":"rate limit exceeded"}`, time.Duration(math.MaxInt64)},
		{"huge uint header saturates", "999999999999999999999999", `{"error":"rate limit exceeded"}`, time.Duration(math.MaxInt64)},
		{"body when header missing", "", `{"error":"rate limit exceeded","retry_after":3}`, 3 * time.Second},
		{"float body when header missing", "", `{"error":"rate limit exceeded","retry_after":2.5}`, 2500 * time.Millisecond},
		{"body zero", "", `{"error":"rate limit exceeded","retry_after":0}`, 0},
		{"body negative", "", `{"error":"rate limit exceeded","retry_after":-5}`, 0},
		{"huge body saturates", "", `{"error":"rate limit exceeded","retry_after":9223372036854775807}`, time.Duration(math.MaxInt64)},
		{"body when header unparseable", "soon", `{"error":"rate limit exceeded","retry_after":3}`, 3 * time.Second},
		{"body when header signed", "+5", `{"error":"rate limit exceeded","retry_after":2.5}`, 2500 * time.Millisecond},
		{"body when header negative", "-1", `{"error":"rate limit exceeded","retry_after":2.5}`, 2500 * time.Millisecond},
		{"body when header huge non-digits", "99999999999999999999foo", `{"error":"rate limit exceeded","retry_after":3}`, 3 * time.Second},
		{"neither", "", `{"error":"rate limit exceeded"}`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := makeClient(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.header != "" {
					w.Header().Set("Retry-After", tc.header)
				}
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(tc.body))
			})
			_, err := client.GetHistoricalInferences(context.Background(), 42, HistoricalInferencesQuery{})
			var rlErr *RateLimitError
			require.ErrorAs(t, err, &rlErr)
			require.Equal(t, tc.want, rlErr.RetryAfter)
		})
	}
}

func TestRateLimitRetryAfterFallsBackToBody(t *testing.T) {
	runRateLimitRetryAfterCases(t, func(t *testing.T, h http.HandlerFunc) *apiClient {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		return testClient(t, srv.URL, "http://data.example/api")
	})
}

func TestRateLimitRetryAfterComposition(t *testing.T) {
	runRateLimitRetryAfterCases(t, func(t *testing.T, h http.HandlerFunc) *apiClient {
		return testClientWithHandler(t, h)
	})

	t.Run("future http-date header", func(t *testing.T) {
		future := time.Now().Add(10 * time.Second).UTC().Format(http.TimeFormat)
		client := testClientWithHandler(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", future)
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate limit exceeded","retry_after":999}`))
		})
		_, err := client.GetHistoricalInferences(context.Background(), 42, HistoricalInferencesQuery{})
		var rlErr *RateLimitError
		require.ErrorAs(t, err, &rlErr)
		require.GreaterOrEqual(t, rlErr.RetryAfter, 7*time.Second)
		require.LessOrEqual(t, rlErr.RetryAfter, 11*time.Second)
	})

	t.Run("non-finite body floats ignored", func(t *testing.T) {
		for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
			val := v
			require.Equal(t, time.Duration(0), rateLimitRetryAfter("", &val))
		}
	})
}

func TestRateLimitDebugLogIncludesRetryAfter(t *testing.T) {
	var buf bytes.Buffer
	logger := zerolog.New(&buf).Level(zerolog.DebugLevel)
	client := testClientWithHandler(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"rate limit exceeded"}`))
	}, WithLogger(logger))

	_, err := client.GetNetworkInference(context.Background(), 42)
	require.Error(t, err)
	require.Contains(t, buf.String(), "retry_after=5s")
}

func assertTopicsRoute404IsPlainAPIError(t *testing.T, makeClient func(t *testing.T, h http.HandlerFunc) *apiClient) {
	t.Helper()
	// A disabled or invalid network shows up as a 404 on /topics; that is not
	// a missing topic.
	var hits int
	client := makeClient(t, func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"network not enabled"}`))
	})

	iterations := 0
	for _, err := range client.GetTopics() {
		iterations++
		require.Error(t, err)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr)
		require.Equal(t, http.StatusNotFound, apiErr.StatusCode)
		require.NotErrorIs(t, err, ErrTopicNotFound)
		require.ErrorIs(t, err, errors.ErrNotFound)
	}
	require.Equal(t, 1, iterations, "GetTopics must yield the fetch error rather than returning empty")

	_, err := client.GetTopic(42)
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrTopicNotFound)
	require.ErrorIs(t, err, errors.ErrNotFound)
	require.Equal(t, 2, hits)
}

func TestTopicsRoute404IsPlainAPIError(t *testing.T) {
	assertTopicsRoute404IsPlainAPIError(t, func(t *testing.T, h http.HandlerFunc) *apiClient {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		return testClient(t, srv.URL, "http://data.example/api")
	})
}

func TestTopicsRoute404IsPlainAPIErrorComposition(t *testing.T) {
	assertTopicsRoute404IsPlainAPIError(t, func(t *testing.T, h http.HandlerFunc) *apiClient {
		return testClientWithHandler(t, h)
	})
}

func runDataAPIErrorsCarryNoGatewaySentinelsCases(t *testing.T, makeClient func(t *testing.T, h http.HandlerFunc) *apiClient) {
	t.Helper()
	sentinels := []error{ErrInsufficientBalance, ErrTopicNotFound, ErrRateLimited}
	cases := []struct {
		name     string
		status   int
		body     string
		wantKind errors.Kind
	}{
		{"404", http.StatusNotFound, `{"detail":"Not found."}`, errors.ErrNotFound},
		{"402", http.StatusPaymentRequired, `{"error":"payment required"}`, errors.ErrBadRequest},
		{"429", http.StatusTooManyRequests, `{"error":"rate limit exceeded","retry_after":3}`, errors.ErrTooManyRequests},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := makeClient(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.status == http.StatusTooManyRequests {
					w.Header().Set("Retry-After", "7")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			calls := map[string]func() error{
				"ListDatasets": func() error {
					_, err := client.ListDatasets(context.Background())
					return err
				},
				"GetCandles": func() error {
					_, err := client.GetCandles(context.Background(), CandleQuery{DatasetID: 1})
					return err
				},
			}
			for name, call := range calls {
				err := call()
				require.Error(t, err, name)

				var apiErr *APIError
				require.ErrorAs(t, err, &apiErr, name)
				require.Equal(t, tc.status, apiErr.StatusCode, name)
				require.ErrorIs(t, err, tc.wantKind, name)
				for _, s := range sentinels {
					require.NotErrorIs(t, err, s, "%s: unexpected sentinel %v", name, s)
				}
				var rlErr *RateLimitError
				require.False(t, errors.As(err, &rlErr), name)
			}
		})
	}
}

func TestDataAPIErrorsCarryNoGatewaySentinels(t *testing.T) {
	runDataAPIErrorsCarryNoGatewaySentinelsCases(t, func(t *testing.T, h http.HandlerFunc) *apiClient {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		return testClient(t, "http://gateway.example", srv.URL+"/api")
	})
}

func TestDataAPIErrorsCarryNoGatewaySentinelsComposition(t *testing.T) {
	runDataAPIErrorsCarryNoGatewaySentinelsCases(t, func(t *testing.T, h http.HandlerFunc) *apiClient {
		return testClientWithHandler(t, h)
	})
}

func TestGetHistoricalInferences(t *testing.T) {
	var sawQueries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/testnet/historical/inference/42", r.URL.Path)
		require.Equal(t, "Bearer forge_sk_test", r.Header.Get("Authorization"))
		sawQueries = append(sawQueries, r.URL.RawQuery)

		next := any("4410")
		if r.URL.Query().Get("cursor") != "" {
			next = nil
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"metadata": map[string]any{
				"network":           "testnet",
				"topic_id":          42,
				"label_names":       []string{"y"},
				"outlier_resistant": true,
			},
			"inferences": []map[string]any{
				{
					"timestamp_utc":  "2026-11-30T12:00:00.123456Z",
					"height_tx":      5123,
					"nonce":          4410,
					"combined_value": []string{"97123.45"},
					"naive_value":    []string{"97000.01"},
				},
			},
			"pagination": map[string]any{
				"limit":         1,
				"next_cursor":   next,
				"rows_returned": 1,
			},
		})
	}))
	defer srv.Close()

	client := testClient(t, srv.URL, "http://data.example/api")

	page, err := client.GetHistoricalInferences(context.Background(), 42, HistoricalInferencesQuery{Limit: 1})
	require.NoError(t, err)
	require.Equal(t, "testnet", page.Metadata.Network)
	require.Equal(t, int64(42), page.Metadata.TopicID)
	require.Equal(t, []string{"y"}, page.Metadata.LabelNames)
	require.True(t, page.Metadata.OutlierResistant)
	require.Len(t, page.Inferences, 1)
	row := page.Inferences[0]
	require.Equal(t, time.Date(2026, 11, 30, 12, 0, 0, 123456000, time.UTC), row.TimestampUTC.UTC())
	require.Equal(t, int64(5123), row.HeightTx)
	require.Equal(t, int64(4410), row.Nonce)
	require.Equal(t, []string{"97123.45"}, row.CombinedValue)
	require.Equal(t, []string{"97000.01"}, row.NaiveValue)
	require.Equal(t, 1, page.Pagination.Limit)
	require.Equal(t, 1, page.Pagination.RowsReturned)
	require.NotNil(t, page.Pagination.NextCursor)

	page, err = client.GetHistoricalInferences(context.Background(), 42, HistoricalInferencesQuery{
		Limit:  1,
		Cursor: *page.Pagination.NextCursor,
	})
	require.NoError(t, err)
	require.Nil(t, page.Pagination.NextCursor)

	_, err = client.GetHistoricalInferences(context.Background(), 42, HistoricalInferencesQuery{})
	require.NoError(t, err)

	require.Equal(t, []string{"limit=1", "cursor=4410&limit=1", ""}, sawQueries)

	_, err = client.GetHistoricalInferences(context.Background(), 42, HistoricalInferencesQuery{Limit: -1})
	require.Error(t, err)
	require.Len(t, sawQueries, 3, "a negative limit is rejected before any request")

	_, err = client.GetHistoricalInferences(context.Background(), 42, HistoricalInferencesQuery{Cursor: "   "})
	require.Error(t, err)
	require.Len(t, sawQueries, 3, "a whitespace-only cursor is rejected before any request")
}

func TestGetHistoricalInferencesCursorComposition(t *testing.T) {
	var sawQueries []string
	client := testClientWithHandler(t, func(w http.ResponseWriter, r *http.Request) {
		sawQueries = append(sawQueries, r.URL.RawQuery)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"metadata":   map[string]any{"network": "testnet", "topic_id": 42},
			"inferences": []any{},
			"pagination": map[string]any{"limit": 100, "next_cursor": nil, "rows_returned": 0},
		})
	})

	_, err := client.GetHistoricalInferences(context.Background(), 42, HistoricalInferencesQuery{Cursor: "   "})
	require.Error(t, err)
	require.Contains(t, err.Error(), "cursor")
	require.Empty(t, sawQueries, "whitespace-only cursor must fail before making an HTTP request")

	_, err = client.GetHistoricalInferences(context.Background(), 42, HistoricalInferencesQuery{Cursor: " 4410 "})
	require.NoError(t, err)
	require.Equal(t, []string{"cursor=+4410+"}, sawQueries, "non-empty cursor must be forwarded unchanged without trimming")
}

func TestIterCandlesNativeShape(t *testing.T) {
	var rowQueries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !assert.Equal(t, "forge_sk_test", r.Header.Get("X-API-Key")) {
			http.Error(w, "bad key", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/datasets/search/":
			if !assert.Equal(t, "btcusd", r.URL.Query().Get("ticker")) {
				http.Error(w, "bad ticker", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"count": 1,
				"results": []map[string]any{
					{"id": 3, "name": "tiingo_btcusd_1min", "metadata": map[string]any{"ticker": "btcusd"},
						"created_at": "2026-09-30T13:15:49Z", "updated_at": "2026-09-30T14:28:19Z"},
				},
			})
		case "/api/rows/":
			rowQueries = append(rowQueries, r.URL.RawQuery)
			if r.URL.Query().Get("offset") == "" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"count": 2,
					"next":  "/api/rows/?dataset_name=tiingo_btcusd_1min&limit=1&offset=1",
					"results": []map[string]any{
						{
							"dataset_id": 3,
							"timestamp":  "2024-01-01T00:00:00Z",
							"values": map[string]any{
								"open": 100.5, "high": 110.0, "low": 90.25, "close": 105.0,
								"volume": 12.5, "volume_notional": 1300.0, "trades_done": 42,
							},
						},
					},
				})
				return
			}
			if !assert.Equal(t, "1", r.URL.Query().Get("offset")) {
				http.Error(w, "expected offset=1", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"count": 2,
				"next":  nil,
				"results": []map[string]any{
					{
						"dataset_id": 3,
						"timestamp":  "2024-01-01T00:01:00Z",
						"values": map[string]any{
							"open": 105.0, "high": 106.0, "low": 104.0, "close": 105.5,
							"volume": 1.0, "volume_notional": 105.5, "trades_done": 3,
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := testClient(t, "http://gateway.example", srv.URL+"/api")

	var pages [][]Candle
	for candles, err := range client.IterCandles(context.Background(), CandleQuery{
		Ticker:   "btcusd",
		Start:    time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
		Ordering: "timestamp",
		Limit:    1,
	}) {
		require.NoError(t, err)
		pages = append(pages, candles)
	}
	require.Len(t, pages, 2)
	require.Len(t, rowQueries, 2)
	require.NotContains(t, rowQueries[0], "offset=")
	require.Contains(t, rowQueries[1], "offset=1")

	require.Equal(t, 3, pages[0][0].DatasetID)
	require.Equal(t, 100.5, pages[0][0].Open)
	require.Equal(t, 105.0, pages[0][0].Close)
	require.Equal(t, 42, pages[0][0].TradesDone)
}
