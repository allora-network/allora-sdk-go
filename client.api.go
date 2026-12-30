package allora

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/brynbellomy/go-utils/errors"
	"github.com/rs/zerolog"

	"github.com/allora-network/allora-sdk-go/metrics"
)

// Network is the gateway path segment (not a Cosmos chain id).
type Network string

const (
	NetworkTestnet  Network = "testnet"
	NetworkMainnet  Network = "mainnet"
	NetworkOffchain Network = "offchain"

	defaultAPINetwork = NetworkMainnet

	// DefaultAPIBaseURL is the Forge API Gateway origin used when WithBaseURL is omitted.
	DefaultAPIBaseURL = "https://api.developer.allora.network"
	// DefaultDataAPIBaseURL is the Forge Data (Atlas) root used when WithDataBaseURL is omitted.
	DefaultDataAPIBaseURL = "https://forge-data.allora.network/api"

	maxAPIResponseBytes = 32 << 20 // 32 MiB
)

// APIClient is the public Forge HTTP surface (gateway topics/inferences + Atlas candles).
type APIClient interface {
	GetTopics() iter.Seq2[*Topic, error]
	GetTopic(topicID uint64) (*Topic, error)
	GetNetworkInference(ctx context.Context, topicID uint64) (*NetworkInference, error)
	GetHistoricalInferences(ctx context.Context, topicID uint64, q HistoricalInferencesQuery) (*HistoricalInferences, error)
	IterCandles(ctx context.Context, q CandleQuery) iter.Seq2[[]Candle, error]
}

type apiClient struct {
	url        string // API Gateway origin (defaults to DefaultAPIBaseURL)
	dataURL    string // Forge Data / Atlas origin including /api (defaults to DefaultDataAPIBaseURL)
	apiKey     string
	network    Network
	httpClient *http.Client
	logger     zerolog.Logger
}

var _ APIClient = (*apiClient)(nil)

// NewAPIClient constructs a Forge API client.
// apiKey is sent as Bearer (gateway) and X-API-Key (Atlas); the server validates it.
// Gateway and data base URLs default to DefaultAPIBaseURL and DefaultDataAPIBaseURL;
// override with WithBaseURL / WithDataBaseURL (e.g. local or stage).
func NewAPIClient(apiKey string, opts ...APIClientOption) (*apiClient, error) {
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return nil, errors.New("ALLORA_API_KEY is required")
	}

	client := &apiClient{
		url:     DefaultAPIBaseURL,
		dataURL: DefaultDataAPIBaseURL,
		apiKey:  apiKey,
		network: defaultAPINetwork,
		httpClient: &http.Client{
			Timeout:   30 * time.Second,
			Transport: http.DefaultTransport,
		},
		logger: zerolog.Nop(),
	}

	for _, opt := range opts {
		opt(client)
	}

	switch client.network {
	case NetworkTestnet, NetworkMainnet, NetworkOffchain:
	default:
		return nil, errors.Errorf("unsupported network %q (want testnet|mainnet|offchain)", client.network)
	}

	// Refuse cross-host redirects so custom auth headers (esp. X-API-Key) are
	// never forwarded to an unexpected origin. net/http only strips Authorization.
	client.httpClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if len(via) == 0 {
			return nil
		}
		origin := via[0].URL
		if req.URL.Scheme != origin.Scheme || req.URL.Host != origin.Host {
			return errors.Errorf("refusing cross-host redirect to %s", req.URL.Host)
		}
		return nil
	}
	return client, nil
}

type APIClientOption func(*apiClient)

// WithBaseURL overrides the API Gateway origin (default: DefaultAPIBaseURL).
func WithBaseURL(baseURL string) APIClientOption {
	return func(c *apiClient) {
		c.url = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	}
}

// WithDataBaseURL overrides the Forge Data (Atlas) API root (default: DefaultDataAPIBaseURL).
// Must include the /api prefix (e.g. https://host/api).
func WithDataBaseURL(baseURL string) APIClientOption {
	return func(c *apiClient) {
		c.dataURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	}
}

// WithNetwork sets the gateway network path segment (testnet|mainnet|offchain).
// Defaults to mainnet when omitted.
func WithNetwork(network Network) APIClientOption {
	return func(c *apiClient) {
		c.network = network
	}
}

// WithHTTPClient replaces the underlying *http.Client with a shallow copy of
// hc so the caller's shared client is not mutated. CheckRedirect is still set
// by NewAPIClient.
//
// Timeout: if hc leaves Timeout unset (0), the value already configured on the
// SDK client is inherited.
//
// Transport: if hc leaves Transport unset (nil), the transport already
// configured on the SDK client (default transport, or an earlier
// WithBackoff/WithMetrics wrapper) is inherited. If hc DOES supply a
// Transport, the caller replaces the SDK's transport stack entirely: any
// WithBackoff/WithDefaultBackoff/WithMetrics wrapper configured earlier is
// discarded, regardless of option order. Prefer WithHTTPClient before
// WithDefaultBackoff when both a custom Transport and retries are needed.
func WithHTTPClient(hc *http.Client) APIClientOption {
	return func(c *apiClient) {
		if hc == nil {
			return
		}
		cp := *hc
		if cp.Transport == nil {
			cp.Transport = c.httpClient.Transport
		}
		if cp.Timeout == 0 {
			cp.Timeout = c.httpClient.Timeout
		}
		c.httpClient = &cp
	}
}

// WithBackoff configures roundTripper / max / jitter for exponential delays.
func WithBackoff(baseDelay, maxDelay time.Duration, jitter float64) APIClientOption {
	return func(c *apiClient) {
		t := BackoffTransport{
			roundTripper: c.httpClient.Transport,
			baseDelay:    baseDelay,
			maxDelay:     maxDelay,
			jitterFrac:   jitter,
			maxAttempts:  defaultMaxAttempts,
			logger:       &c.logger,
		}
		c.httpClient.Transport = &t
	}
}

// WithDefaultBackoff configures the HTTP client transport with default
// exponential backoff parameters.
func WithDefaultBackoff() APIClientOption {
	return func(c *apiClient) {
		t := BackoffTransport{
			roundTripper: c.httpClient.Transport,
			baseDelay:    defaultBaseDelay,
			maxDelay:     defaultMaxDelay,
			jitterFrac:   defaultJitterFrac,
			maxAttempts:  defaultMaxAttempts,
			logger:       &c.logger,
		}
		c.httpClient.Transport = &t
	}
}

// WithMetrics wraps the transport with a Prometheus metrics collector
func WithMetrics() APIClientOption {
	return func(c *apiClient) {
		c.httpClient.Transport = metrics.NewMetricsRoundTripper(c.httpClient.Transport)
	}
}

// WithTimeout sets the timeout for the HTTP client
func WithTimeout(d time.Duration) APIClientOption {
	return func(c *apiClient) {
		c.httpClient.Timeout = d
	}
}

// WithLogger sets the logger. Safe to call after WithDefaultBackoff / WithBackoff
// because those options store a pointer to the client's logger field.
func WithLogger(logger zerolog.Logger) APIClientOption {
	return func(c *apiClient) {
		c.logger = logger
	}
}

// APIError is a non-2xx HTTP response from Forge Gateway or Atlas.
//
// For gateway responses, an APIError also matches a status sentinel under
// errors.Is: 402 ErrInsufficientBalance, 429 ErrRateLimited, and 404
// ErrTopicNotFound on topic routes (GetNetworkInference,
// GetHistoricalInferences) when Code is "topic_not_found". A 429 is returned
// as a *RateLimitError, which wraps the *APIError. Other statuses, 401 and
// code-less 404s included, are a plain *APIError.
type APIError struct {
	StatusCode int
	// Message is the "error" field of the response body, if any.
	Message string
	// Code is the machine-readable "code" field of the response body (for
	// example "topic_not_found", "network_not_enabled", "invalid_network",
	// "network_not_supported" or "invalid_topic_id"), or "" when absent.
	Code string
	Body string

	sentinel error // status sentinel matched by errors.Is, or nil
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("API error: status=%d message=%s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("API error: status=%d", e.StatusCode)
}

// Unwrap exposes the status sentinel so errors.Is(err, ErrInsufficientBalance)
// and the others work through *APIError.
func (e *APIError) Unwrap() error { return e.sentinel }

// RateLimitError is a gateway 429. RetryAfter comes from the Retry-After
// header, else from the body's retry_after seconds, else zero. It matches
// ErrRateLimited under errors.Is, and errors.As still finds the *APIError.
type RateLimitError struct {
	*APIError
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("%s retry_after=%s", e.APIError.Error(), e.RetryAfter)
}

// Unwrap returns the underlying *APIError.
func (e *RateLimitError) Unwrap() error { return e.APIError }

var (
	// ErrInsufficientBalance matches gateway 402 responses: the account balance
	// is too low for the call (for historical inference, below the minimum
	// balance; for latest inference, below the per-call price or spend limit).
	ErrInsufficientBalance = errors.Sentinel("insufficient balance")

	// ErrTopicNotFound is returned by GetTopic when the id is absent from the
	// catalog, and matches gateway 404 responses from topic routes
	// (GetNetworkInference, GetHistoricalInferences) whose body code is
	// "topic_not_found". Code-less 404s, any other 404 code, and a 404 from
	// GetTopics stay a plain *APIError.
	ErrTopicNotFound = errors.Sentinel("topic not found", errors.ErrNotFound)

	// ErrRateLimited matches gateway 429 responses. Use errors.As with a
	// *RateLimitError to read Retry-After.
	ErrRateLimited = errors.Sentinel("rate limited", errors.ErrTooManyRequests)
)

// gatewayCodeTopicNotFound is the gateway error body code for an unknown
// topic. Code-less 404s (e.g. invalid network or invalid topic_id) and other
// 404 codes (network_not_enabled, invalid_network, network_not_supported,
// invalid_topic_id) stay a plain *APIError.
const gatewayCodeTopicNotFound = "topic_not_found"

// errorScope says how a route's HTTP errors map to sentinels and status kinds.
type errorScope int

const (
	// errorScopePlain: Atlas routes (no gateway sentinels; default HTTP status kinds).
	errorScopePlain errorScope = iota
	// errorScopeGateway: gateway route not tied to one topic (e.g. /topics).
	errorScopeGateway
	// errorScopeGatewayTopic: gateway route for one topic; 404 means the topic.
	errorScopeGatewayTopic
)

// gatewayStatusSentinel returns the sentinel a gateway error maps to, or nil.
func gatewayStatusSentinel(scope errorScope, status int, code string) error {
	switch {
	case scope == errorScopePlain:
		return nil
	case status == http.StatusPaymentRequired:
		return ErrInsufficientBalance
	case status == http.StatusTooManyRequests:
		return ErrRateLimited
	case status == http.StatusNotFound &&
		scope == errorScopeGatewayTopic &&
		code == gatewayCodeTopicNotFound:
		return ErrTopicNotFound
	default:
		return nil
	}
}

const maxRetryAfterSeconds = uint64(math.MaxInt64 / int64(time.Second))

// parseRetryAfterOK parses an HTTP Retry-After header (non-negative integer
// delta-seconds or RFC HTTP-date). It returns (delay, true) when the header is
// present and valid—including literal "0" or a past HTTP-date—and (0, false)
// when absent or malformed. Delays exceeding math.MaxInt64 saturate to
// math.MaxInt64.
func parseRetryAfterOK(header string) (time.Duration, bool) {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0, false
	}
	if isASCIIDigits(header) {
		secs, err := strconv.ParseUint(header, 10, 64)
		if err != nil || secs > maxRetryAfterSeconds {
			return time.Duration(math.MaxInt64), true
		}
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(header); err == nil {
		d := time.Until(t)
		if d <= 0 {
			return 0, true
		}
		return d, true
	}
	return 0, false
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// rateLimitRetryAfter prefers a valid Retry-After header (including literal
// "0" and past HTTP-dates) and falls back to the body's finite non-negative
// retry_after seconds when the header is absent or unparseable.
func rateLimitRetryAfter(header string, bodySeconds *float64) time.Duration {
	if d, ok := parseRetryAfterOK(header); ok {
		return d
	}
	if bodySeconds == nil {
		return 0
	}
	s := *bodySeconds
	if math.IsNaN(s) || math.IsInf(s, 0) || s <= 0 {
		return 0
	}
	ns := s * float64(time.Second)
	if ns >= float64(math.MaxInt64) {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(ns)
}

// ErrDatasetNotFound is returned when a ticker/dataset cannot be resolved in Atlas.
var ErrDatasetNotFound = errors.Sentinel("dataset not found", errors.ErrNotFound)

// ErrAmbiguousTicker is returned when a ticker matches multiple Atlas datasets
// and no unique 1-minute preference can be applied.
var ErrAmbiguousTicker = errors.Sentinel("ambiguous ticker", errors.ErrBadRequest)

type gatewayErrorBody struct {
	Error string `json:"error"`
	Code  string `json:"code"`
	// RetryAfter is the 429 body's retry delay in seconds.
	RetryAfter *float64 `json:"retry_after"`
}

type authStyle int

const (
	authGatewayBearer authStyle = iota
	authDataAPIKey
)

func (c *apiClient) resolveURL(base, path string, queryParams map[string]string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	*u = *u.JoinPath(strings.TrimPrefix(path, "/"))
	query := u.Query()
	for k, v := range queryParams {
		query.Set(k, v)
	}
	u.RawQuery = query.Encode()
	return u.String(), nil
}

func (c *apiClient) gatewayURL(path string, queryParams map[string]string) (string, error) {
	return c.resolveURL(c.url, path, queryParams)
}

func (c *apiClient) dataURLPath(path string, queryParams map[string]string) (string, error) {
	return c.resolveURL(c.dataURL, path, queryParams)
}

func (c *apiClient) setAuth(req *http.Request, style authStyle) {
	req.Header.Set("Accept", "application/json")
	switch style {
	case authDataAPIKey:
		req.Header.Set("X-API-Key", c.apiKey)
	default:
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
}

// doJSON calls a gateway route that is not tied to one topic.
func (c *apiClient) doJSON(ctx context.Context, methodName, method, reqURL string, dest any) error {
	return c.doJSONWithAuth(ctx, methodName, method, reqURL, c.url, dest, authGatewayBearer, errorScopeGateway)
}

// doTopicJSON calls a gateway route for one topic, where 404 means the topic.
func (c *apiClient) doTopicJSON(ctx context.Context, methodName, method, reqURL string, dest any) error {
	return c.doJSONWithAuth(ctx, methodName, method, reqURL, c.url, dest, authGatewayBearer, errorScopeGatewayTopic)
}

func (c *apiClient) doDataJSON(ctx context.Context, methodName, method, reqURL string, dest any) error {
	return c.doJSONWithAuth(ctx, methodName, method, reqURL, c.dataURL, dest, authDataAPIKey, errorScopePlain)
}

func (c *apiClient) doJSONWithAuth(
	ctx context.Context,
	methodName, method, reqURL, endpoint string,
	dest any,
	style authStyle,
	scope errorScope,
) (err error) {
	start := time.Now()
	outcome := "success"
	defer func() {
		c.recordAPIMetrics(endpoint, methodName, outcome, start)
	}()

	req, err := http.NewRequestWithContext(ctx, method, reqURL, nil)
	if err != nil {
		outcome = "request_build_error"
		return errors.WithMessage(err, "failed to create request")
	}
	c.setAuth(req, style)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		// BackoffTransport may already have classified this error (including a
		// non-idempotent retry veto). Keep that verdict; only classify once.
		if errors.GetRetryability(err) == errors.UnknownRetryability {
			err = classifyTransportError(req, err)
		}
		outcome = classifyAPIError(err)
		return errors.WithMessage(err, "failed to execute request")
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes+1))
	if err != nil {
		outcome = "read_error"
		return errors.WithMessage(err, "failed to read response body")
	}
	if int64(len(body)) > maxAPIResponseBytes {
		outcome = "response_too_large"
		return errors.Errorf("response body exceeds %d bytes", maxAPIResponseBytes)
	}

	if resp.StatusCode != http.StatusOK {
		outcome = "http_" + strconv.Itoa(resp.StatusCode)
		var ge gatewayErrorBody
		_ = json.Unmarshal(body, &ge)
		apiErr := &APIError{
			StatusCode: resp.StatusCode,
			Message:    ge.Error,
			Code:       ge.Code,
			Body:       string(body),
			sentinel:   gatewayStatusSentinel(scope, resp.StatusCode, ge.Code),
		}
		var httpErr error = apiErr
		if scope != errorScopePlain && resp.StatusCode == http.StatusTooManyRequests {
			httpErr = &RateLimitError{
				APIError:   apiErr,
				RetryAfter: rateLimitRetryAfter(resp.Header.Get("Retry-After"), ge.RetryAfter),
			}
		}
		// Debug: callers / higher methods may log the returned error at Error.
		c.logger.Debug().
			Err(httpErr).
			Int("status", resp.StatusCode).
			Str("endpoint", endpoint).
			Str("method", methodName).
			Str("url", reqURL).
			Msg("forge api request failed")

		retry := errors.NonRetryable
		// Mirror the transport: only advertise retryable for idempotent methods.
		if isRetryableStatus(resp.StatusCode) && isIdempotent(method) {
			retry = errors.Retryable
		}
		fault := errors.FaultUpstream
		if resp.StatusCode < 500 {
			fault = errors.FaultCaller
		}
		kind := httpStatusKind(scope, resp.StatusCode)
		return errors.Wrap(
			httpErr,
			"forge api request failed",
			kind, errors.StatusCode(resp.StatusCode), fault, retry,
			"endpoint", endpoint, "method", methodName,
		)
	}

	if dest == nil {
		return nil
	}
	if err := json.Unmarshal(body, dest); err != nil {
		outcome = "decode_error"
		return errors.WithMessage(err, "failed to decode response")
	}
	return nil
}

func (c *apiClient) recordAPIMetrics(endpoint, method, outcome string, start time.Time) {
	metrics.ObserveRPCRequest("http_api", endpoint, "api", method, outcome, 1, time.Since(start))
	metrics.ObserveRPCAttempts("http_api", "api", method, outcome, 1)
}

func classifyAPIError(err error) string {
	switch {
	case err == nil:
		return "success"
	case errors.Is(err, context.Canceled):
		return "context_canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "context_deadline"
	case errors.IsRetryable(err):
		return "retryable_" + errors.GetFault(err).String()
	default:
		return "error_" + errors.GetFault(err).String()
	}
}

// httpStatusKind maps an HTTP status to a go-utils Kind so category predicates
// (errors.Is(err, errors.ErrNotFound), …) agree for HTTP errors and sentinels.
func httpStatusKind(scope errorScope, code int) errors.Kind {
	switch {
	case scope != errorScopePlain && code == http.StatusPaymentRequired:
		// go-utils has no 402 Kind; leave unknown on gateway routes so 402 does
		// not match ErrBadRequest, while preserving Atlas 402 -> ErrBadRequest.
		return errors.KindUnknown
	case code == http.StatusNotFound:
		return errors.ErrNotFound
	case code == http.StatusTooManyRequests:
		return errors.ErrTooManyRequests
	case code == http.StatusUnauthorized:
		return errors.ErrUnauthorized
	case code == http.StatusForbidden:
		return errors.ErrForbidden
	case code == http.StatusServiceUnavailable:
		return errors.ErrServiceUnavailable
	case code >= 500:
		return errors.ErrInternalServerError
	default:
		return errors.ErrBadRequest
	}
}
