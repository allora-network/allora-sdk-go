package codec_test

import (
	"encoding/json"
	"testing"

	abcitypes "github.com/cometbft/cometbft/abci/types"
	"github.com/stretchr/testify/require"

	"github.com/allora-network/allora-sdk-go/codec"
)

// Proto attribute text retains its JSON type, except for framing attributes.
// Non-JSON text remains a string, including text that only differs from JSON
// null by case.
func TestParseUntypedEvent_ProtoMessageKeepsJSONTypes(t *testing.T) {
	cdc := codec.NewCodec()
	ev := &abcitypes.Event{
		Type: "emissions.v9.EventNetworkLossSet",
		Attributes: []abcitypes.EventAttribute{
			{Key: "topic_id", Value: `"73"`},
			{Key: "minimum_weight", Value: `"0.125"`},
			{Key: "sample_count", Value: `17`},
			{Key: "is_active", Value: `true`},
			{Key: "addresses", Value: `["allo1a","allo1b"]`},
			{Key: "bundle", Value: `{"combined_value":"-0.0148"}`},
			{Key: "value_bundle", Value: `null`},
			{Key: "legacy_note", Value: `not valid JSON`},
			{Key: "Null", Value: "NULL"},
			{Key: "mode", Value: "EndBlock"},
			{Key: "msg_index", Value: "0"},
		},
	}
	require.False(t, cdc.IsTypedEvent(ev), "the fixture must take the untyped path")

	raw, err := cdc.ParseUntypedEvent(ev)
	require.NoError(t, err)

	var got map[string]any
	require.NoError(t, json.Unmarshal(raw, &got))
	require.Equal(t, map[string]any{
		"topic_id":       "73",
		"minimum_weight": "0.125",
		"sample_count":   float64(17),
		"is_active":      true,
		"addresses":      []any{"allo1a", "allo1b"},
		"bundle":         map[string]any{"combined_value": "-0.0148"},
		"value_bundle":   nil,
		"legacy_note":    "not valid JSON",
		"Null":           "NULL",
		"mode":           "EndBlock",
		"msg_index":      "0",
	}, got)
}

func TestParseUntypedEvent_BareTypesKeepStringAttributes(t *testing.T) {
	cdc := codec.NewCodec()
	cases := []struct {
		name string
		ev   *abcitypes.Event
		want string
	}{
		{
			name: "delegate",
			ev: &abcitypes.Event{Type: "delegate", Attributes: []abcitypes.EventAttribute{
				{Key: "validator", Value: "allo1valoper"},
				{Key: "delegator", Value: "allo1delegator"},
				{Key: "amount", Value: "1000uallo"},
				{Key: "new_shares", Value: "1000.000000000000000000"},
			}},
			want: `{"amount":"1000uallo","delegator":"allo1delegator","new_shares":"1000.000000000000000000","validator":"allo1valoper"}`,
		},
		{
			name: "cancel_unbonding_delegation",
			ev: &abcitypes.Event{Type: "cancel_unbonding_delegation", Attributes: []abcitypes.EventAttribute{
				{Key: "amount", Value: "1000uallo"},
				{Key: "validator", Value: "allo1valoper"},
				{Key: "delegator", Value: "allo1delegator"},
				{Key: "creation_height", Value: "12345"},
			}},
			want: `{"amount":"1000uallo","creation_height":"12345","delegator":"allo1delegator","validator":"allo1valoper"}`,
		},
		{
			name: "edit_validator",
			ev: &abcitypes.Event{Type: "edit_validator", Attributes: []abcitypes.EventAttribute{
				{Key: "commission_rate", Value: "0.100000000000000000"},
				{Key: "min_self_delegation", Value: "1"},
			}},
			want: `{"commission_rate":"0.100000000000000000","min_self_delegation":"1"}`,
		},
		{
			name: "transfer",
			ev: &abcitypes.Event{Type: "transfer", Attributes: []abcitypes.EventAttribute{
				{Key: "recipient", Value: "allo1recipient"},
				{Key: "sender", Value: "allo1sender"},
				{Key: "amount", Value: "1000uallo"},
			}},
			want: `{"amount":"1000uallo","recipient":"allo1recipient","sender":"allo1sender"}`,
		},
		{
			name: "withdraw_rewards",
			ev: &abcitypes.Event{Type: "withdraw_rewards", Attributes: []abcitypes.EventAttribute{
				{Key: "amount", Value: "1000uallo"},
				{Key: "validator", Value: "allo1valoper"},
				{Key: "delegator", Value: "allo1delegator"},
			}},
			want: `{"amount":"1000uallo","delegator":"allo1delegator","validator":"allo1valoper"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.False(t, cdc.IsTypedEvent(tc.ev), "the fixture must take the untyped path")
			raw, err := cdc.ParseUntypedEvent(tc.ev)
			require.NoError(t, err)
			require.Equal(t, tc.want, string(raw))

			var got map[string]any
			require.NoError(t, json.Unmarshal(raw, &got))
			for key, value := range got {
				require.IsTypef(t, "", value, "attribute %q must stay a JSON string", key)
			}
		})
	}
}

func TestParseUntypedEvent_LegacyNestedAttributesRemainJSON(t *testing.T) {
	cdc := codec.NewCodec()
	ev := loadEventFixture(t, "v9_endblock_network_loss_set_9977446.json")
	raw, err := cdc.ParseUntypedEvent(&ev)
	require.NoError(t, err)

	var attrs map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &attrs))
	var topicID string
	require.NoError(t, json.Unmarshal(attrs["topic_id"], &topicID))
	require.NotEmpty(t, topicID)

	var bundle struct {
		OneOutInfererForecasterValues [][]string `json:"one_out_inferer_forecaster_values"`
	}
	require.NoError(t, json.Unmarshal(attrs["bundle"], &bundle))
	require.NotEmpty(t, bundle.OneOutInfererForecasterValues)
	require.NotEmpty(t, bundle.OneOutInfererForecasterValues[0])

	var mode string
	require.NoError(t, json.Unmarshal(attrs["mode"], &mode))
	require.Equal(t, "EndBlock", mode)
}
