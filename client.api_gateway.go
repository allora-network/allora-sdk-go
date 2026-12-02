package allora

import (
	"context"
	"fmt"
	"iter"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/brynbellomy/go-utils/errors"
)

// LabeledValue is one label entry in a network-inference bundle.
type LabeledValue struct {
	LabelName string `json:"label_name"`
	Value     string `json:"value"`
}

// WorkerInference is one worker's labeled values (inferer or forecaster).
type WorkerInference struct {
	Worker string         `json:"worker"`
	Values []LabeledValue `json:"values"`
}

// NetworkInference is the Forge gateway inference payload.
type NetworkInference struct {
	Network                                 string            `json:"network"`
	TopicID                                 int64             `json:"topic_id"`
	CombinedValue                           []LabeledValue    `json:"combined_value"`
	NaiveValue                              []LabeledValue    `json:"naive_value,omitempty"`
	LabelNames                              []string          `json:"label_names,omitempty"`
	Nonce                                   int64             `json:"nonce,omitempty"`
	ExtraData                               string            `json:"extra_data,omitempty"`
	TimestampMs                             int64             `json:"timestamp_ms"`
	ConsensusTime                           time.Time         `json:"consensus_time"`
	HeightTx                                int64             `json:"height_tx"`
	InferenceBlockHeight                    string            `json:"inference_block_height"`
	InfererValues                           []WorkerInference `json:"inferer_values"`
	ForecasterValues                        []WorkerInference `json:"forecaster_values"`
	CachedAt                                time.Time         `json:"cached_at"`
	NextPredictionExpectedAt                time.Time         `json:"next_prediction_expected_at"`
	IsStale                                 bool              `json:"is_stale"`
	SecondsLate                             *float64          `json:"seconds_late"`
	NetworkInference                        string            `json:"network_inference"`
	NetworkInferenceNormalized              string            `json:"network_inference_normalized"`
	TokenDecimals                           int               `json:"token_decimals"`
	Timestamp                               int64             `json:"timestamp"`
	ConfidenceIntervalPercentiles           []string          `json:"confidence_interval_percentiles"`
	ConfidenceIntervalPercentilesNormalized []string          `json:"confidence_interval_percentiles_normalized"`
	ConfidenceIntervalValues                []string          `json:"confidence_interval_values"`
	ConfidenceIntervalValuesNormalized      []string          `json:"confidence_interval_values_normalized"`
}

type gatewayTopicsResponse struct {
	Network  string    `json:"network"`
	Count    int       `json:"count"`
	CachedAt time.Time `json:"cached_at"`
	Topics   []Topic   `json:"topics"`
}

// Topic is a Forge gateway catalog entry (native wire shape).
// LatestNetworkInference is attached client-side by GetTopic (best-effort) and
// is not part of the gateway topics list payload.
type Topic struct {
	ID                     int64      `json:"id"`
	Creator                string     `json:"creator"`
	Metadata               string     `json:"metadata"`
	LossMethod             string     `json:"loss_method"`
	EpochLastEnded         int64      `json:"epoch_last_ended"`
	EpochLength            int64      `json:"epoch_length"`
	GroundTruthLag         int64      `json:"ground_truth_lag"`
	WorkerSubmissionWindow int64      `json:"worker_submission_window"`
	CreatedAt              *time.Time `json:"created_at,omitempty"`

	LatestNetworkInference *NetworkInference `json:"latest_network_inference,omitempty"`
}

func (c *apiClient) GetTopics() iter.Seq2[*Topic, error] {
	return func(yield func(*Topic, error) bool) {
		topics, err := c.fetchTopics(context.Background())
		if err != nil {
			c.logger.Error().Err(err).Msg("failed to get topics")
			yield(nil, err)
			return
		}
		for i := range topics {
			if !yield(&topics[i], nil) {
				return
			}
		}
	}
}

// GetTopic returns one topic from the gateway catalog and best-effort attaches
// the latest network inference. The gateway has no single-topic route yet, so
// this scans the catalog list. Missing ids return ErrTopicNotFound. Inference
// failures leave LatestNetworkInference nil so catalog metadata stays
// independently usable (inference is a separately billed route).
func (c *apiClient) GetTopic(topicID uint64) (*Topic, error) {
	topics, err := c.fetchTopics(context.Background())
	if err != nil {
		return nil, err
	}
	for i := range topics {
		if uint64(topics[i].ID) != topicID {
			continue
		}
		topic := topics[i]
		inf, err := c.GetNetworkInference(context.Background(), topicID)
		if err != nil {
			c.logger.Warn().Err(err).Uint64("topic_id", topicID).Msg("latest inference unavailable")
		} else {
			topic.LatestNetworkInference = inf
		}
		return &topic, nil
	}
	return nil, errors.Wrap(ErrTopicNotFound, "get topic", "topic_id", topicID)
}

func (c *apiClient) fetchTopics(ctx context.Context) ([]Topic, error) {
	var resp gatewayTopicsResponse
	reqURL, err := c.gatewayURL(string(c.network)+"/topics", nil)
	if err != nil {
		return nil, errors.WithMessage(err, "could not parse url")
	}
	if err := c.doJSON(ctx, "GetTopics", http.MethodGet, reqURL, &resp); err != nil {
		return nil, err
	}
	return resp.Topics, nil
}

// GetNetworkInference returns the latest network inference for topicID.
func (c *apiClient) GetNetworkInference(ctx context.Context, topicID uint64) (*NetworkInference, error) {
	path := fmt.Sprintf("%s/inference/%d", c.network, topicID)
	reqURL, err := c.gatewayURL(path, nil)
	if err != nil {
		return nil, errors.WithMessage(err, "could not parse url")
	}

	var inf NetworkInference
	if err := c.doTopicJSON(ctx, "GetNetworkInference", http.MethodGet, reqURL, &inf); err != nil {
		return nil, err
	}
	return &inf, nil
}

// HistoricalInferencesQuery selects one page of GetHistoricalInferences.
// The zero value asks for the first page at the gateway's default page size.
type HistoricalInferencesQuery struct {
	// Limit is the page size, sent as the "limit" query param. Zero means
	// unset and leaves it to the gateway default; a negative value is an
	// error. The gateway caps it at its maximum.
	Limit int
	// Cursor is the previous page's Pagination.NextCursor, sent as the
	// "cursor" query param. Empty starts at the newest row the gateway serves.
	Cursor string
}

// HistoricalInference is one row of network-inference history. CombinedValue
// and NaiveValue line up by index with HistoricalInferencesMetadata.LabelNames.
type HistoricalInference struct {
	TimestampUTC  time.Time `json:"timestamp_utc"`
	HeightTx      int64     `json:"height_tx"`
	Nonce         int64     `json:"nonce"`
	CombinedValue []string  `json:"combined_value"`
	NaiveValue    []string  `json:"naive_value"`
}

// HistoricalInferencesMetadata describes the topic a history page belongs to.
type HistoricalInferencesMetadata struct {
	Network          string   `json:"network"`
	TopicID          int64    `json:"topic_id"`
	LabelNames       []string `json:"label_names"`
	OutlierResistant bool     `json:"outlier_resistant"`
}

// HistoricalInferencesPagination is the cursor state of a history page.
// NextCursor is nil on the last page.
type HistoricalInferencesPagination struct {
	Limit        int     `json:"limit"`
	NextCursor   *string `json:"next_cursor"`
	RowsReturned int     `json:"rows_returned"`
}

// HistoricalInferences is one page from GET /{network}/historical/inference/{topic_id}.
// Rows are ordered newest first.
type HistoricalInferences struct {
	Metadata   HistoricalInferencesMetadata   `json:"metadata"`
	Inferences []HistoricalInference          `json:"inferences"`
	Pagination HistoricalInferencesPagination `json:"pagination"`
}

// GetHistoricalInferences returns one page of past network inferences for
// topicID. To read further back, call it again with Cursor set to the
// returned Pagination.NextCursor until that is nil.
//
// The gateway requires a minimum account balance for this route; below it the
// error matches ErrInsufficientBalance.
func (c *apiClient) GetHistoricalInferences(
	ctx context.Context,
	topicID uint64,
	q HistoricalInferencesQuery,
) (*HistoricalInferences, error) {
	if q.Limit < 0 {
		return nil, errors.Errorf("limit must be positive when set (got %d)", q.Limit)
	}
	query := map[string]string{}
	if q.Limit > 0 {
		query["limit"] = strconv.Itoa(q.Limit)
	}
	if cursor := strings.TrimSpace(q.Cursor); cursor != "" {
		query["cursor"] = cursor
	}

	path := fmt.Sprintf("%s/historical/inference/%d", c.network, topicID)
	reqURL, err := c.gatewayURL(path, query)
	if err != nil {
		return nil, errors.WithMessage(err, "could not parse url")
	}

	var page HistoricalInferences
	if err := c.doTopicJSON(ctx, "GetHistoricalInferences", http.MethodGet, reqURL, &page); err != nil {
		return nil, err
	}
	return &page, nil
}
