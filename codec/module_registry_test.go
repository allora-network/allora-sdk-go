package codec_test

import (
	"testing"

	circuittypes "cosmossdk.io/x/circuit/types"
	evidencetypes "cosmossdk.io/x/evidence/types"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	cosmossdktypes "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	govv1beta1types "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
	paramsproposal "github.com/cosmos/cosmos-sdk/x/params/types/proposal"
	"github.com/cosmos/gogoproto/proto"
	icacontrollertypes "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/controller/types"
	icahosttypes "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/host/types"
	icatypes "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/types"
	ibcfeetypes "github.com/cosmos/ibc-go/v8/modules/apps/29-fee/types"
	"github.com/stretchr/testify/require"

	"github.com/allora-network/allora-sdk-go/codec"
)

// uncachedAny returns an Any with its value encoded but no cached concrete
// value, forcing the codec to resolve the type URL through its registry.
func uncachedAny(t *testing.T, msg proto.Message, typeURL string) *codectypes.Any {
	t.Helper()

	packed, err := codectypes.NewAnyWithValue(msg)
	require.NoError(t, err)
	require.Equal(t, typeURL, packed.TypeUrl)

	return &codectypes.Any{TypeUrl: packed.TypeUrl, Value: packed.Value}
}

func TestCodecDecodesChainModuleMessages(t *testing.T) {
	cdc := codec.NewCodec()

	cases := []struct {
		name    string
		typeURL string
		msg     proto.Message
	}{
		{
			name:    "auth MsgUpdateParams",
			typeURL: "/cosmos.auth.v1beta1.MsgUpdateParams",
			msg:     &authtypes.MsgUpdateParams{},
		},
		{
			name:    "circuit MsgAuthorizeCircuitBreaker",
			typeURL: "/cosmos.circuit.v1.MsgAuthorizeCircuitBreaker",
			msg:     &circuittypes.MsgAuthorizeCircuitBreaker{},
		},
		{
			name:    "circuit MsgTripCircuitBreaker",
			typeURL: "/cosmos.circuit.v1.MsgTripCircuitBreaker",
			msg:     &circuittypes.MsgTripCircuitBreaker{},
		},
		{
			name:    "circuit MsgResetCircuitBreaker",
			typeURL: "/cosmos.circuit.v1.MsgResetCircuitBreaker",
			msg:     &circuittypes.MsgResetCircuitBreaker{},
		},
		{
			name:    "evidence MsgSubmitEvidence",
			typeURL: "/cosmos.evidence.v1beta1.MsgSubmitEvidence",
			msg: &evidencetypes.MsgSubmitEvidence{
				Submitter: "allo1test",
				Evidence: uncachedAny(t,
					&evidencetypes.Equivocation{Height: 42},
					"/cosmos.evidence.v1beta1.Equivocation",
				),
			},
		},
		{
			name:    "ICA controller MsgRegisterInterchainAccount",
			typeURL: "/ibc.applications.interchain_accounts.controller.v1.MsgRegisterInterchainAccount",
			msg:     &icacontrollertypes.MsgRegisterInterchainAccount{},
		},
		{
			name:    "ICA controller MsgSendTx",
			typeURL: "/ibc.applications.interchain_accounts.controller.v1.MsgSendTx",
			msg:     &icacontrollertypes.MsgSendTx{},
		},
		{
			name:    "ICA controller MsgUpdateParams",
			typeURL: "/ibc.applications.interchain_accounts.controller.v1.MsgUpdateParams",
			msg:     &icacontrollertypes.MsgUpdateParams{},
		},
		{
			name:    "ICA host MsgUpdateParams",
			typeURL: "/ibc.applications.interchain_accounts.host.v1.MsgUpdateParams",
			msg:     &icahosttypes.MsgUpdateParams{},
		},
		{
			name:    "ICA host MsgModuleQuerySafe",
			typeURL: "/ibc.applications.interchain_accounts.host.v1.MsgModuleQuerySafe",
			msg:     &icahosttypes.MsgModuleQuerySafe{},
		},
		{
			name:    "IBC fee MsgPayPacketFee",
			typeURL: "/ibc.applications.fee.v1.MsgPayPacketFee",
			msg:     &ibcfeetypes.MsgPayPacketFee{},
		},
		{
			name:    "IBC fee MsgPayPacketFeeAsync",
			typeURL: "/ibc.applications.fee.v1.MsgPayPacketFeeAsync",
			msg:     &ibcfeetypes.MsgPayPacketFeeAsync{},
		},
		{
			name:    "IBC fee MsgRegisterPayee",
			typeURL: "/ibc.applications.fee.v1.MsgRegisterPayee",
			msg:     &ibcfeetypes.MsgRegisterPayee{},
		},
		{
			name:    "IBC fee MsgRegisterCounterpartyPayee",
			typeURL: "/ibc.applications.fee.v1.MsgRegisterCounterpartyPayee",
			msg:     &ibcfeetypes.MsgRegisterCounterpartyPayee{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msgAny := uncachedAny(t, tc.msg, tc.typeURL)

			parsed, err := cdc.ParseTxMessage(msgAny)
			require.NoError(t, err)
			require.IsType(t, tc.msg, parsed)

			jsonBz, err := cdc.MarshalJSON(msgAny)
			require.NoError(t, err)
			require.Contains(t, string(jsonBz), tc.typeURL)
		})
	}
}

func TestCodecDecodesChainAccountTypes(t *testing.T) {
	cdc := codec.NewCodec()

	cases := []struct {
		name    string
		typeURL string
		account proto.Message
	}{
		{
			name:    "auth BaseAccount",
			typeURL: "/cosmos.auth.v1beta1.BaseAccount",
			account: &authtypes.BaseAccount{},
		},
		{
			name:    "auth ModuleAccount",
			typeURL: "/cosmos.auth.v1beta1.ModuleAccount",
			account: &authtypes.ModuleAccount{
				BaseAccount: &authtypes.BaseAccount{},
				Name:        "fee_collector",
			},
		},
		{
			name:    "ICA InterchainAccount",
			typeURL: "/ibc.applications.interchain_accounts.v1.InterchainAccount",
			account: icatypes.NewInterchainAccount(
				&authtypes.BaseAccount{}, "allo1owner",
			),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			accountAny := uncachedAny(t, tc.account, tc.typeURL)

			var account cosmossdktypes.AccountI
			require.NoError(t, cdc.UnpackAny(accountAny, &account))
			require.IsType(t, tc.account, account)

			// UnpackAny caches the concrete value on the Any, so use a fresh one
			// to exercise GenesisAccount resolution through the registry.
			genesisAccountAny := uncachedAny(t, tc.account, tc.typeURL)

			var genesisAccount authtypes.GenesisAccount
			require.NoError(t, cdc.UnpackAny(genesisAccountAny, &genesisAccount))
			require.IsType(t, tc.account, genesisAccount)
		})
	}

	t.Run("auth ModuleCredential", func(t *testing.T) {
		credentialAny := uncachedAny(t,
			&authtypes.ModuleCredential{ModuleName: "scheduler"},
			"/cosmos.auth.v1beta1.ModuleCredential",
		)

		var pubKey cryptotypes.PubKey
		require.NoError(t, cdc.UnpackAny(credentialAny, &pubKey))
		require.IsType(t, &authtypes.ModuleCredential{}, pubKey)
	})
}

func TestCodecDecodesLegacyParameterChangeProposal(t *testing.T) {
	cdc := codec.NewCodec()
	proposal := &paramsproposal.ParameterChangeProposal{
		Title:       "Update staking params",
		Description: "Exercise the legacy gov v1beta1 content registry",
		Changes: []paramsproposal.ParamChange{{
			Subspace: "staking",
			Key:      "MaxValidators",
			Value:    "100",
		}},
	}
	proposalAny := uncachedAny(t, proposal, "/cosmos.params.v1beta1.ParameterChangeProposal")

	var content govv1beta1types.Content
	require.NoError(t, cdc.UnpackAny(proposalAny, &content))
	require.IsType(t, &paramsproposal.ParameterChangeProposal{}, content)

	msg := &govv1beta1types.MsgSubmitProposal{
		Content:        proposalAny,
		InitialDeposit: cosmossdktypes.NewCoins(),
		Proposer:       "allo1proposer",
	}
	parsed, err := cdc.ParseTxMessage(uncachedAny(t,
		msg, "/cosmos.gov.v1beta1.MsgSubmitProposal",
	))
	require.NoError(t, err)

	submitProposal, ok := parsed.(*govv1beta1types.MsgSubmitProposal)
	require.True(t, ok, "got %T", parsed)
	require.IsType(t,
		&paramsproposal.ParameterChangeProposal{},
		submitProposal.Content.GetCachedValue(),
	)
}

func TestCodecLinksSchedulerTypes(t *testing.T) {
	// scheduler has no sdk.Msg implementations in allora-chain v0.17.2/v0.18.0;
	// linking the module registers its gogo protobuf types for JSON/Any users.
	require.NotNil(t, proto.MessageType("scheduler.v1.Task"))
	require.NotNil(t, proto.MessageType("scheduler.v1.GenesisState"))
}
