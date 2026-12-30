# Forge API — response shapes (SDK alignment contract)

**Purpose:** single source of truth for **public SDK types** when porting the Forge HTTP client to Python, TypeScript, or other languages.

**Rule (Go PR #29, current):** public SDK types **are** the Forge API Gateway / Forge Data (Atlas) wire shapes. No Upshot `/v2` compat wrappers.

**Reference implementation:** https://github.com/allora-network/allora-sdk-go/pull/29  
**Linear:** [ENGN-9548](https://linear.app/alloralabs/issue/ENGN-9548)

| Go file | Owns |
|---------|------|
| `client.api.go` | Defaults, auth, HTTP engine, sentinels |
| `client.api_gateway.go` | Topics, `NetworkInference`, `HistoricalInferences` |
| `client.api_data.go` | Datasets + candles |
| `http_backoff.go` | Optional retries |

---

## 0. Endpoints & auth

```
                    API key (server validates)
                          │
          ┌───────────────┴───────────────┐
          ▼                               ▼
   API Gateway                      Forge Data / Atlas
   Authorization: Bearer            X-API-Key: …
   {DefaultAPIBaseURL}              {DefaultDataAPIBaseURL}
   /{network}/topics                /datasets/
   /{network}/inference/{id}        /datasets/search/?ticker=
   /{network}/historical/           /rows/?…
     inference/{id}
```

| Constant | Default |
|----------|---------|
| Gateway | `https://api.developer.allora.network` |
| Data (must include `/api`) | `https://forge-data.allora.network/api` |
| Network path segment | `mainnet` (`testnet` \| `mainnet` \| `offchain`) |

- Do **not** mix auth headers across backends.
- Do **not** invent fields the backend does not return.
- Prefer **normalized** inference decimals (`network_inference_normalized`) for “price” display; raw `network_inference` is a base-unit integer.

---

## 1. Topics — `GET /{network}/topics`

### Envelope

```json
{
  "network": "mainnet",
  "count": 1,
  "cached_at": "2026-07-14T10:40:00Z",
  "topics": [ /* Topic */ ]
}
```

### `Topic` (public SDK type = gateway wire)

```json
{
  "id": 72,
  "creator": "allo1…",
  "metadata": "BTC 5min",
  "loss_method": "mse",
  "epoch_last_ended": 0,
  "epoch_length": 720,
  "ground_truth_lag": 1,
  "worker_submission_window": 10,
  "created_at": "2026-01-01T00:00:00Z"
}
```

| JSON field | Type | Notes |
|------------|------|--------|
| `id` | int64 | Topic id |
| `creator` | string | Bech32 / address |
| `metadata` | string | Free-form title (e.g. `"BTC 5min"`) |
| `loss_method` | string | |
| `epoch_last_ended` | int64 | |
| `epoch_length` | int64 | |
| `ground_truth_lag` | int64 | |
| `worker_submission_window` | int64 | |
| `created_at` | RFC3339 \| null | Optional |

There is **no** single-topic gateway route yet: `GetTopic(id)` scans the catalog list and returns the catalog `Topic` in a single request (without calling `/inference`).

---

## 2. Network inference — `GET /{network}/inference/{topic_id}`

No query params. SDKs request unsigned inferences only; they do not expose the gateway's `evm_chain_id` signing option.

### `NetworkInference` (public SDK type = flat gateway JSON)

```json
{
  "network": "mainnet",
  "topic_id": 72,
  "combined_value": [{ "label_name": "y", "value": "0.00006678" }],
  "naive_value": [{ "label_name": "y", "value": "0.00006" }],
  "label_names": ["y"],
  "nonce": 0,
  "extra_data": "",
  "timestamp_ms": 1784025644244,
  "consensus_time": "2026-07-14T10:40:00Z",
  "height_tx": 0,
  "inference_block_height": "",
  "inferer_values": [{ "worker": "allo1…", "values": [{ "label_name": "y", "value": "…" }] }],
  "forecaster_values": [],
  "cached_at": "2026-07-14T10:40:45Z",
  "next_prediction_expected_at": "2026-07-14T10:45:00Z",
  "is_stale": false,
  "seconds_late": null,
  "network_inference": "66781380725120668592",
  "network_inference_normalized": "0.00006678",
  "token_decimals": 18,
  "timestamp": 1784025644,
  "confidence_interval_percentiles": ["…"],
  "confidence_interval_percentiles_normalized": ["…"],
  "confidence_interval_values": ["…"],
  "confidence_interval_values_normalized": ["…"]
}
```

### Nested helpers

```json
{ "label_name": "y", "value": "0.00006678" }

{ "worker": "allo1…", "values": [ /* LabeledValue */ ] }
```

| Prefer for prices | Avoid as “price” |
|-------------------|------------------|
| `network_inference_normalized` | `network_inference` (base units) |
| `confidence_interval_values_normalized` | raw CI values when decimals matter |

The gateway also sends `"signature": ""` on unsigned responses. SDKs ignore it.

---

## 2b. Inference history — `GET /{network}/historical/inference/{topic_id}`

Query params (both optional):

| Param | Type | Notes |
|-------|------|-------|
| `limit` | positive int | Page size. Gateway default 100, capped at its max (5000). Omit to use the default. |
| `cursor` | int (as string) | The previous page's `pagination.next_cursor`. Omit for the first page. |

Requires a minimum account balance: below it the gateway returns 402
`{"error":"insufficient balance for historical access"}`. Rows are newest
first; the gateway leaves out the most recent few inferences and limits how far
back it reads. `offchain` is not served.

### `HistoricalInferences` (public SDK type = gateway wire)

```json
{
  "metadata": {
    "network": "mainnet",
    "topic_id": 72,
    "label_names": ["y"],
    "outlier_resistant": true
  },
  "inferences": [
    {
      "timestamp_utc": "2026-11-30T12:00:00.123456Z",
      "height_tx": 5123,
      "nonce": 4410,
      "combined_value": ["97123.45"],
      "naive_value": ["97000.01"]
    }
  ],
  "pagination": {
    "limit": 100,
    "next_cursor": "4410",
    "rows_returned": 1
  }
}
```

- `combined_value[i]` / `naive_value[i]` belong to `metadata.label_names[i]`.
- `next_cursor` is `null` on the last page.
- Pagination stays simple: one method call returns one page. Callers loop on `next_cursor`.

---

## 3. Atlas datasets

Base: `{data_base_url}/…` (includes `/api`).

### `GET /datasets/` and `GET /datasets/search/?ticker=`

```json
{
  "count": 1,
  "next": null,
  "previous": null,
  "results": [
    {
      "id": 3,
      "name": "tiingo_btcusd_1min",
      "description": null,
      "metadata": { "ticker": "btcusd" },
      "owner_key_id": null,
      "created_at": "2026-09-30T13:15:49Z",
      "updated_at": "2026-09-30T14:28:19Z"
    }
  ]
}
```

**Ticker resolution (when caller passes ticker, not dataset id/name):**

1. `GET /datasets/search/?ticker={lower}`  
2. 0 matches → `dataset not found`  
3. 1 match → use it  
4. Many matches → prefer unique name containing `1min` or suffix `_1m`; else `ambiguous ticker` (caller must pass dataset id/name)

---

## 4. Candles / rows — `GET /rows/`

### Page envelope (`CandlePage`)

```json
{
  "count": 2,
  "next": "/api/rows/?dataset_name=tiingo_btcusd_1min&limit=250&offset=250",
  "previous": null,
  "results": [ /* rows decoded to Candle */ ]
}
```

### Wire row (Atlas)

Either aggregate top-level OHLC **or** nested `values`:

```json
{
  "id": 1,
  "dataset_id": 3,
  "timestamp": "2024-01-01T00:00:00Z",
  "created_at": "2024-01-01T00:00:01Z",
  "open": 100.5,
  "high": 110.0,
  "low": 90.25,
  "close": 105.0,
  "volume": 12.5,
  "count": 42,
  "values": {
    "open": 100.5,
    "high": 110.0,
    "low": 90.25,
    "close": 105.0,
    "volume": 12.5,
    "volume_notional": 1300.0,
    "trades_done": 42
  }
}
```

### `Candle` (public SDK type after decode)

| Field | JSON | Type |
|-------|------|------|
| `dataset_id` | `dataset_id` | int |
| `timestamp` | `timestamp` | time (RFC3339) |
| `open` / `high` / `low` / `close` / `volume` | same | float64 |
| `volume_notional` | `volume_notional` | float64, optional |
| `trades_done` | `trades_done` | int, optional |
| `count` | `count` | int, optional (aggregates) |

**Pagination:** follow `next` (absolute or root-relative). Same host as data API only. Cap pages; detect cycles via **canonical** URL keys (sorted query encode).

---

## 5. Public method surface (align names across SDKs)

| Capability | Go | Suggested other SDKs |
|------------|-----|----------------------|
| List topics | `GetTopics()` → stream of `Topic` | `get_all_topics` / `getAllTopics` → `Topic[]` |
| One topic (catalog entry) | `GetTopic(id)` → `Topic` | `get_topic` / `getTopic` |
| Latest inference (unsigned) | `GetNetworkInference(ctx, id)` → `NetworkInference` | `get_network_inference` |
| Inference history page | `GetHistoricalInferences(ctx, id, HistoricalInferencesQuery{Limit, Cursor})` → `HistoricalInferences` | `get_historical_inferences(topic_id, limit=, cursor=)` / `getHistoricalInferences(topicId, {limit, cursor})` |
| One candle page | `GetCandles(query)` → `CandlePage` | `get_candles` |
| All candle pages | `IterCandles(query)` | async iterator / generator |
| Datasets | `ListDatasets`, `FindDatasetsByTicker` | same |

Constructor: require API key; dual base URLs; default network `mainnet`; optional HTTP client / timeout / backoff.

---

## 6. Errors (semantic)

Gateway HTTP errors map the same way in every SDK. The base error always
carries status, message (`error` field of the body), code (`code` field of
the body, empty when absent) and raw body.

| Gateway status | Go | Meaning |
|----------------|----|---------|
| 402 | `ErrInsufficientBalance` | balance too low (history minimum, per-call price, spend limit) |
| 404 on a topic route with `code == "topic_not_found"` | `ErrTopicNotFound` | unknown topic. Topic routes: latest inference, history. The gateway returns 503 for unknown topics today and is moving to 404 with `code: "topic_not_found"`; SDKs map only 404s whose body `code` is `"topic_not_found"` (code-less 404s stay a plain `*APIError`). |
| 429 | `ErrRateLimited` + `*RateLimitError{RetryAfter}` | rate limited. `RetryAfter` uses a valid `Retry-After` header (non-negative integer seconds or RFC HTTP-date, including literal `0` and past dates), else the body's finite non-negative numeric `retry_after` (seconds), else zero. |
| 401, 404 from `/topics`, 404 without `code` or with any other `code`, anything else | `*APIError` | 401: missing, invalid or revoked key. 404 on `/topics` or code-less 404s on topic routes: disabled/invalid network or invalid `topic_id`. |

Error bodies are `{"error": "...", "code": "..."}`, plus `retry_after`
(numeric seconds) on 429. SDKs expose `code` and tolerate its absence. 404 responses
that stay a plain `APIError` even on topic routes: code-less 404s (e.g.
`invalid network`, `invalid topic_id`) and codes such as `network_not_enabled`,
`invalid_network`, `network_not_supported`, `invalid_topic_id`.

`X-RateLimit-Limit` is the rate-limit bucket capacity (currently 60), not a
requests-per-second figure. The SDKs do not read it.

Go: for non-2xx HTTP responses, declare `var apiErr *APIError` and pass
`&apiErr` to `errors.As`; the sentinels match with `errors.Is`. Atlas errors
are plain `*APIError` with no sentinel.

Retries (optional backoff transport): only 408, 429 and 5xx, only for
idempotent methods. Never 401, 402 or 404.

Other sentinels:

| Sentinel / kind | When |
|-----------------|------|
| Topic not found | id missing from catalog (`GetTopic`), or gateway 404 with `code == "topic_not_found"` on a topic route |
| Dataset not found | ticker search empty |
| Ambiguous ticker | multiple datasets, no unique 1m pick |

---

## 7. Checklist for Python / TypeScript ports

- [ ] Public topic type uses gateway fields (`id`, `metadata`, …) — **not** Upshot `topic_id` / `topic_name`
- [ ] Public inference type is flat `NetworkInference` (or language-native decode of the same JSON) — **not** slim `{combined_value, naive_value}` only, and not a required Upshot nested envelope unless you keep a **deprecated** adapter
- [ ] Candles are float OHLCV + `timestamp` — **not** string OHLC + `continuation_token`
- [ ] Prod defaults: gateway + `https://forge-data.allora.network/api`
- [ ] Dual auth headers correct
- [ ] `next` URL host check + pagination cycle/cap
- [ ] Prefer `network_inference_normalized` for human prices
- [ ] No signed-inference option and no signature fields on `NetworkInference`
- [ ] History method sends exactly `limit` and `cursor`; returns the §2b shape
- [ ] Gateway status → error mapping per §6
- [ ] Unit tests with mocked gateway/Atlas JSON from this doc

When unsure: **match Go’s exported structs and JSON tags** in `client.api_gateway.go` / `client.api_data.go`.
