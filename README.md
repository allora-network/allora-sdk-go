# Allora SDK Go

A high-performance Go client SDK for the Allora Network blockchain, providing comprehensive access to query services across Allora custom modules and Cosmos SDK base modules.

## Features

- **Multi-endpoint support**: Connect to multiple RPC endpoints with automatic load balancing
- **Fault tolerance**: Automatic failover and retry mechanisms with exponential backoff
- **Health tracking**: Built-in client health monitoring and automatic recovery
- **Protocol abstraction**: Currently supports gRPC, extensible for other protocols
- **Comprehensive coverage**: Query support for:
  - Allora Emissions module (v9) - 100+ query methods
  - Allora Mint module (v5) - 3 query methods
  - Cosmos SDK Auth module - 5 query methods
  - Cosmos SDK Bank module - 9 query methods  
  - Cosmos SDK Staking module - 14 query methods
  - Tendermint/CometBFT service - 7 service methods
- **Production ready**: Comprehensive error handling, logging, and connection management

## Installation

```bash
go get github.com/allora-network/allora-sdk-go
```

## Quick Start

```go
package main

import (
    "context"
    "fmt"
    "time"

    "github.com/rs/zerolog"
    allora "github.com/allora-network/allora-sdk-go"
)

func main() {
    // Setup logger
    logger := zerolog.New(os.Stdout).With().Timestamp().Logger()

    // Create client configuration with multiple endpoints for redundancy
    config := &allora.ClientConfig{
        Endpoints: []allora.EndpointConfig{
            {
                URL:      "grpc://localhost:9090",
                Protocol: "grpc",
            },
            {
                URL:      "grpc://backup.allora.com:9090",
                Protocol: "grpc",
            },
        },
        RequestTimeout:    30 * time.Second,
        ConnectionTimeout: 10 * time.Second,
    }

    // Create the client
    client, err := allora.NewClient(config, logger)
    if err != nil {
        logger.Fatal().Err(err).Msg("failed to create client")
    }
    defer client.Close()

    ctx := context.Background()

    // Get node information
    nodeInfo, err := client.GetNodeInfo(ctx)
    if err != nil {
        logger.Error().Err(err).Msg("failed to get node info")
        return
    }
    fmt.Printf("Connected to: %s\\n", nodeInfo.DefaultNodeInfo.Moniker)

    // Get latest block
    block, err := client.GetLatestBlock(ctx)
    if err != nil {
        logger.Error().Err(err).Msg("failed to get latest block")
        return
    }
    fmt.Printf("Latest block height: %d\\n", block.SdkBlock.Header.Height)

    // Get account balance
    balance, err := client.BankBalance(ctx, "allo1...", "uallo")
    if err != nil {
        logger.Error().Err(err).Msg("failed to get balance")
        return
    }
    fmt.Printf("Balance: %s\\n", balance.Balance.Amount)

    // Get validators
    validators, err := client.StakingValidators(ctx, "", &allora.PageRequest{Limit: 10})
    if err != nil {
        logger.Error().Err(err).Msg("failed to get validators")
        return
    }
    fmt.Printf("Found %d validators\\n", len(validators.Validators))
}
```

## Privy-Managed Signing (delegated)

By default the SDK signs with a local key (`Wallet`). Alternatively, you can delegate
signing to the Forge backend, which signs with a Privy-managed server wallet — the worker
holds no private key. A local wallet's key (`wallet.PrivKey`) and the backend-backed
`RemoteSigner` both satisfy the `Signer` interface, so `SignTransactionWith` accepts
either. (For a local wallet you can also use the `SignTransaction(unsignedTx, wallet,
params)` convenience wrapper.)

```go
ctx := context.Background()

// The wallet ID and API key are minted in the Forge web app. The signer fetches its
// address + public key from the backend on construction.
signer, err := allora.NewRemoteSigner(ctx, allora.RemoteSignerConfig{
    BackendURL: "https://forge.allora.network",
    APIKey:     os.Getenv("FORGE_API_KEY"),
    WalletID:   os.Getenv("FORGE_SIGNING_WALLET_ID"),
})
if err != nil {
    panic(err)
}

params := &allora.TxParams{
    ChainID:       "allora-testnet-1",
    AccountNumber: accountNumber,
    Sequence:      sequence,
    GasLimit:      200000,
    FeeAmount:     sdk.NewCoins(sdk.NewInt64Coin("uallo", 5000)),
    // FeeGranter: masterAddr, // optional: subsidize gas from a master wallet via feegrant
}

// signer.PubKey().Address() works for any Signer (local key or RemoteSigner); a
// *RemoteSigner additionally offers the signer.AccAddress() convenience helper.
fromAddr := sdk.AccAddress(signer.PubKey().Address())
unsignedTx, _ := allora.CreateUnsignedSendTx(fromAddr, toAddr, amount, params)
signedTx, _ := allora.SignTransactionWith(ctx, unsignedTx, signer, params)
// broadcast signedTx via client.Cosmos().Tx().BroadcastTx(...)
```

The self-managed path — `SignTransaction(unsignedTx, wallet, params)` with a local
`Wallet` — is unchanged.

### Fee granter (optional gas subsidy)

Set `TxParams.FeeGranter` to have the transaction fee paid by another account via an
on-chain feegrant, so a Privy-managed worker can hold no ALLO of its own. The granter is
the Forge **master wallet address**: forge-v2 auto-creates a feegrant from it to each new
signing wallet. That address is **not currently returned by any signing-wallet API
endpoint**, so it must be supplied out-of-band today (forge-v2 configures the master
granter via `PRIVY_MASTER_WALLET_ADDRESS`). Exposing it from the backend — so a
master-wallet rotation does not force every SDK consumer to reconfigure — is tracked
separately in forge-v2.

## Configuration

### Client Configuration

```go
type ClientConfig struct {
    // List of RPC endpoints to connect to
    Endpoints []EndpointConfig
    
    // Timeout for individual requests (default: 30s)
    RequestTimeout time.Duration
    
    // Connection timeout (default: 10s)
    ConnectionTimeout time.Duration
}

type EndpointConfig struct {
    // URL of the endpoint (e.g., "grpc://localhost:9090")
    URL string
    
    // Protocol to use ("grpc" is required for now)
    Protocol string
}
```

### Default Configuration

```go
config := allora.DefaultClientConfig()
// Provides sensible defaults but you'll need to add endpoints
config.Endpoints = []allora.EndpointConfig{
    {URL: "grpc://localhost:9090", Protocol: "grpc"},
}
```

## Forge HTTP Client (Gateway + Market Data)

`NewAPIClient` talks to Forge with your API key. The key is required: the SDK
has no built-in or shared default key, and `NewAPIClient` returns an error when
the key is empty. Get your own free key at https://developer.allora.network.

It talks to two services:

1. **API Gateway** — topics, latest network inferences and inference history
   (`Authorization: Bearer …`)
2. **Forge Data / Atlas** — datasets + OHLCV candles (`X-API-Key: …`)

**Breaking vs previous SDK:** response types are the native Forge/Atlas shapes
(no Upshot compat wrappers). Constructor also returns `(*apiClient, error)`.

- Defaults: gateway `https://api.developer.allora.network`, data
  `https://forge-data.allora.network/api`, network `mainnet`
- Override with `WithBaseURL` / `WithDataBaseURL` / `WithNetwork` /
  `WithHTTPClient` / `WithTimeout`

```go
client, err := allora.NewAPIClient(os.Getenv("ALLORA_API_KEY"))
if err != nil {
    log.Fatal(err)
}

// Optional overrides for local/stage:
// client, err := allora.NewAPIClient(os.Getenv("ALLORA_API_KEY"),
//     allora.WithBaseURL("http://localhost:8080"),
//     allora.WithDataBaseURL("https://forge-data.stage.allora.run/api"),
//     allora.WithNetwork(allora.NetworkTestnet), // default is mainnet
// )

for topic, err := range client.GetTopics() {
    if err != nil {
        log.Fatal(err)
    }
    _ = topic.ID
    _ = topic.Metadata
}

topic, err := client.GetTopic(72)
if err != nil {
    log.Fatal(err)
}
_ = topic.Metadata

ni, err := client.GetNetworkInference(ctx, 72)
if err != nil {
    log.Fatal(err)
}
_ = ni.NetworkInferenceNormalized

// Inference history, newest first, one page per call. Needs a minimum
// account balance; below it the error matches allora.ErrInsufficientBalance.
q := allora.HistoricalInferencesQuery{Limit: 500}
for {
    page, err := client.GetHistoricalInferences(ctx, 72, q)
    if err != nil {
        log.Fatal(err)
    }
    for _, row := range page.Inferences {
        _ = row.CombinedValue // []string, one per page.Metadata.LabelNames
    }
    if page.Pagination.NextCursor == nil {
        break
    }
    q.Cursor = *page.Pagination.NextCursor
}

for candles, err := range client.IterCandles(ctx, allora.CandleQuery{
    Ticker: "btcusd",
    Start:  time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
    Limit:  250,
}) {
    if err != nil {
        log.Fatal(err)
    }
    for _, candle := range candles {
        _ = candle.Close // float64
    }
}
```

Also on `*apiClient`: `GetCandles`, `ListDatasets`, `FindDatasetsByTicker`.

- Upshot `/v2` is removed; candles come from Atlas
- Topic / inference / candle fields match the Forge gateway and Atlas wire formats
- `GetNetworkInference` returns unsigned inferences only. The `WithEVMChainID` /
  `WithEVMChainIDSlug` options and the signature fields on `NetworkInference`
  were removed.

### Gateway errors

Gateway methods return errors you can test with `errors.Is` / `errors.As`.
For non-2xx gateway responses, `*allora.APIError` (status, message, body code,
body) is reachable with `errors.As`; local validation and transport failures can
return other error types.

| Status | Match with |
|--------|------------|
| 402 | `allora.ErrInsufficientBalance` |
| 404 from `GetNetworkInference` / `GetHistoricalInferences` with body `code` `topic_not_found` | `allora.ErrTopicNotFound` |
| 429 | `allora.ErrRateLimited`; `*allora.RateLimitError` has `RetryAfter` (valid `Retry-After` header including `0` or HTTP-date, else body `retry_after`) |
| 401, 404 from `GetTopics`, 404 without `code` or with any other `code` | `*allora.APIError` (no gateway sentinel; `go-utils/errors` status kinds such as `errors.ErrUnauthorized` and `errors.ErrNotFound` still match with `errors.Is`) |
| other | `*allora.APIError` (no gateway sentinel; matching `go-utils/errors` status kinds still apply) |

```go
_, err := client.GetHistoricalInferences(ctx, 72, allora.HistoricalInferencesQuery{})
var rl *allora.RateLimitError
switch {
case errors.Is(err, allora.ErrInsufficientBalance):
    // top up the account
case errors.As(err, &rl):
    time.Sleep(rl.RetryAfter)
}
```

`WithDefaultBackoff` / `WithBackoff` retry 408, 429 and 5xx responses, as well
as retryable transport errors (such as timeouts and connection resets), on
idempotent requests (`GET`, `HEAD`, `OPTIONS`, `TRACE`). 401, 402 and 404 are
never retried.

## API Reference

### Cosmos SDK Modules

#### Auth Module
- `AuthAccount(ctx, address)` - Get account information
- `AuthAccounts(ctx, pagination)` - List all accounts
- `AuthParams(ctx)` - Get auth module parameters
- `AuthModuleAccount(ctx, name)` - Get module account by name
- `AuthModuleAccounts(ctx)` - List all module accounts

#### Bank Module
- `BankBalance(ctx, address, denom)` - Get account balance for specific denom
- `BankAllBalances(ctx, address, pagination)` - Get all balances for account
- `BankSpendableBalances(ctx, address, pagination)` - Get spendable balances
- `BankTotalSupply(ctx, pagination)` - Get total supply of all tokens
- `BankSupplyOf(ctx, denom)` - Get supply of specific denom
- `BankParams(ctx)` - Get bank module parameters
- `BankDenomMetadata(ctx, denom)` - Get metadata for specific denom
- `BankDenomsMetadata(ctx, pagination)` - Get metadata for all denoms
- `BankDenomOwners(ctx, denom, pagination)` - Get owners of specific denom

#### Staking Module
- `StakingValidators(ctx, status, pagination)` - List validators
- `StakingValidator(ctx, validatorAddr)` - Get specific validator
- `StakingValidatorDelegations(ctx, validatorAddr, pagination)` - Get validator delegations
- `StakingDelegation(ctx, delegatorAddr, validatorAddr)` - Get specific delegation
- `StakingDelegatorDelegations(ctx, delegatorAddr, pagination)` - Get all delegator delegations
- `StakingPool(ctx)` - Get staking pool information
- `StakingParams(ctx)` - Get staking parameters
- And more...

#### Tendermint/CometBFT Service
- `GetNodeInfo(ctx)` - Get node information
- `GetSyncing(ctx)` - Get sync status
- `GetLatestBlock(ctx)` - Get latest block
- `GetBlockByHeight(ctx, height)` - Get block by height
- `GetLatestValidatorSet(ctx, pagination)` - Get latest validator set
- `GetValidatorSetByHeight(ctx, height, pagination)` - Get validator set by height
- `Status(ctx)` - Get node status

### Allora Modules

#### Emissions v10 Migration Notes

The SDK now targets the emissions v10 query surface. This is a breaking API update for SDK consumers, including `allora-producer` until it bumps to a compatible SDK version.

- REST emissions routes now use the `/emissions/v10` prefix.
- `GetWorkerLatestInferenceByTopicId` was renamed to `GetWorkerLatestInputInferenceByTopicId`, matching the v10 proto API and REST path `/emissions/v10/topics/{topic_id}/workers/{worker_address}/latest_input_inference`.
- `GetOpenReputerSubmissionWindows` and `GetOpenWorkerSubmissionWindows` were added for the new v10 submission-window queries.
- `GetNaiveInfererNetworkRegret` uses `/emissions/v10/naive_inferer_network_regret`; the v9 route segment had the typo `native_inferer_network_regret`.

#### Emissions Module (v10)
100+ query methods including:
- `EmissionsGetParams(ctx)` - Get emissions parameters
- `EmissionsGetTopic(ctx, topicId)` - Get topic information
- `EmissionsGetTotalStake(ctx)` - Get total stake in system
- `EmissionsTopicExists(ctx, topicId)` - Check if topic exists
- `EmissionsIsTopicActive(ctx, topicId)` - Check if topic is active
- And many more...

#### Mint Module (v5)
- `MintParams(ctx)` - Get mint parameters
- `MintInflation(ctx)` - Get current inflation rate
- `MintAnnualProvisions(ctx)` - Get annual provisions

**Note**: Allora module methods currently return `interface{}` until protobuf types are generated. They will be updated to return strongly-typed responses in future versions.

## Load Balancing & Fault Tolerance

The client automatically handles:

- **Round-robin load balancing** among healthy endpoints
- **Automatic failover** when endpoints become unavailable  
- **Exponential backoff** for failed endpoints
- **Health monitoring** with automatic recovery
- **Request retries** with configurable timeouts

### Monitoring Client Health

```go
// Get health status of all clients in the pool
healthStatus := client.GetHealthStatus()
fmt.Printf("Active clients: %v\\n", healthStatus["active_clients"])
fmt.Printf("Cooling clients: %v\\n", healthStatus["cooling_clients"])
```

## Error Handling

The client provides comprehensive error handling:

```go
balance, err := client.BankBalance(ctx, address, denom)
if err != nil {
    // Handle different types of errors
    switch {
    case strings.Contains(err.Error(), "not found"):
        fmt.Println("Account not found")
    case strings.Contains(err.Error(), "connection refused"):
        fmt.Println("Cannot connect to any endpoints")
    default:
        fmt.Printf("Other error: %v\\n", err)
    }
    return
}
```

## Pagination

Many query methods support pagination:

```go
// Get first 50 validators
validators, err := client.StakingValidators(ctx, "", &allora.PageRequest{
    Limit:      50,
    CountTotal: true,
})

// Get next page using key from previous response
if validators.Pagination.NextKey != nil {
    nextValidators, err := client.StakingValidators(ctx, "", &allora.PageRequest{
        Key:   validators.Pagination.NextKey,
        Limit: 50,
    })
}
```

## Chain compatibility

The generated clients and the Go types track the allora-chain revision set by `ALLORA_CHAIN_VERSION` in the [Makefile](Makefile). The versioned `go.mod` dependency also records this revision.

A node returns gRPC status `Unimplemented` when a query is not available in the node's gRPC service. For an HTTP query without a registered route, gRPC-Gateway returns HTTP 501 or 404, depending on its routing mode.

## Development

### Building

```bash
go build ./...
```

### Running Tests

```bash
go test ./...
```

### Linting

```bash
make lint
```

### Protocol Buffer Generation

Install the protobuf compiler and `goimports` before generating clients:

```bash
# protoc: pick one of
brew install protobuf                 # macOS
sudo apt-get install -y protobuf-compiler   # Debian/Ubuntu
# or download a release from https://github.com/protocolbuffers/protobuf/releases

go install golang.org/x/tools/cmd/goimports@latest
export PATH="$(go env GOPATH)/bin:$PATH"
```

`go install` writes to `$(go env GOBIN)` when that variable is set, and to
`$(go env GOPATH)/bin` otherwise. Check that both tools are on `PATH`:

```bash
command -v protoc && command -v goimports
```

The generator stops before writing files if it cannot find `goimports`, and it
exits non-zero if `gofmt` or `goimports` fails on the generated output.

Fetch the pinned proto dependencies and regenerate all clients:

```bash
make dev
```

Each dependency is a standalone clone under `proto-deps/`. Its stamp file
records the remote URL, the pinned revision, and the commit the checkout holds.
A run refetches when any of those disagrees with the current configuration or
with the checkout's `HEAD`, so an interrupted run, a manual checkout, or a
reverted pin all repair themselves. An unchanged pin does no network work.

To regenerate from checkouts that are already present, run `make codegen`.

To fetch every dependency again at its configured revision, run:

```bash
make proto-deps-update
make codegen
```

This target also creates missing checkouts on a fresh clone, and it discards
local changes inside `proto-deps/`. It is the way to fetch a newer commit from
`GOOGLEAPIS_VERSION=master`: ordinary `make dev` keeps an existing `master`
stamp so an unrelated regeneration is reproducible.

To build against a different revision, override the version variable. The
override must differ from the Makefile default, or the existing stamp makes the
run a no-op:

```bash
make ALLORA_CHAIN_VERSION=v0.16.0 dev
```

### Mock Generation

```bash
make mocks
```

`make mocks` runs the mockery version pinned in `.mise.toml` through [mise](https://mise.jdx.dev), so `mise` must be on `PATH`. CI regenerates the mocks and fails if `mocks/` differs from the committed code.

## Roadmap

- [ ] Complete protobuf type generation for Allora modules
- [ ] Add support for JSON-RPC endpoints
- [ ] Add support for Cosmos LCD/REST endpoints
- [ ] Add caching layer for frequently accessed data
- [ ] Add metrics and monitoring integration
- [ ] Add transaction broadcasting support

## Contributing

1. Fork the repository
2. Create your feature branch (`git checkout -b feature/amazing-feature`)
3. Commit your changes (`git commit -m 'Add some amazing feature'`)
4. Push to the branch (`git push origin feature/amazing-feature`)
5. Open a Pull Request

## License

This project is licensed under the Apache License 2.0 - see the LICENSE file for details.
