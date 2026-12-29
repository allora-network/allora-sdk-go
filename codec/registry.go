package codec

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"

	circuittypes "cosmossdk.io/x/circuit/types"
	evidencetypes "cosmossdk.io/x/evidence/types"
	"cosmossdk.io/x/feegrant"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	"github.com/brynbellomy/go-utils/errors"
	abcitypes "github.com/cometbft/cometbft/abci/types"
	cosmoscodec "github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	stdtypes "github.com/cosmos/cosmos-sdk/std"
	cosmossdktypes "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	consensustypes "github.com/cosmos/cosmos-sdk/x/consensus/types"
	distributiontypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	govv1types "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	govv1beta1types "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
	paramsproposal "github.com/cosmos/cosmos-sdk/x/params/types/proposal"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/cosmos/gogoproto/jsonpb"
	"github.com/cosmos/gogoproto/proto"
	"google.golang.org/grpc/encoding"
	"google.golang.org/protobuf/encoding/protojson"
	protov2 "google.golang.org/protobuf/proto"

	// IBC modules
	icacontrollertypes "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/controller/types"
	icahosttypes "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/host/types"
	icatypes "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/types"
	ibcfeetypes "github.com/cosmos/ibc-go/v8/modules/apps/29-fee/types"
	ibctransfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	ibcclient "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	ibcconnection "github.com/cosmos/ibc-go/v8/modules/core/03-connection/types"
	ibcchannel "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"

	ibclightclient "github.com/cosmos/ibc-go/v8/modules/light-clients/07-tendermint"

	// Fee market module the chain runs (skip-mev/feemarket)
	feemarkettypes "github.com/skip-mev/feemarket/x/feemarket/types"

	// x/scheduler has no sdk.Msg or account implementations, so there are no
	// interfaces to register. The blank import runs the generated init functions
	// that add its protobuf types to the gogo registry, without depending on the
	// module's keeper. If the types package gains a RegisterInterfaces function,
	// add it to registerFuncs below.
	_ "github.com/allora-network/allora-chain/x/scheduler/types"

	// OLD VERSIONS of MINT TRANSACTIONS
	mintv1beta1 "github.com/allora-network/allora-chain/x/mint/api/mint/v1beta1"
	mintv2 "github.com/allora-network/allora-chain/x/mint/api/mint/v2"
	mintv5 "github.com/allora-network/allora-chain/x/mint/types"

	// mintv3 "github.com/allora-network/allora-chain/x/mint/api/mint/v3"
	// mintv4 "github.com/allora-network/allora-chain/x/mint/api/mint/v4"
	// mintv5 "github.com/allora-network/allora-chain/x/mint/api/mint/v5"

	// emissions "github.com/allora-network/allora-chain/x/emissions/types"
	// OLD VERSIONS of EMISSIONS TRANSACTIONS
	emissionsv2 "github.com/allora-network/allora-chain/x/emissions/api/emissions/v2"
	emissionsv3 "github.com/allora-network/allora-chain/x/emissions/api/emissions/v3"
	emissionsv4 "github.com/allora-network/allora-chain/x/emissions/api/emissions/v4"
	emissionsv5 "github.com/allora-network/allora-chain/x/emissions/api/emissions/v5"
	emissionsv6 "github.com/allora-network/allora-chain/x/emissions/api/emissions/v6"
	emissionsv7 "github.com/allora-network/allora-chain/x/emissions/api/emissions/v7"
	emissionsv8 "github.com/allora-network/allora-chain/x/emissions/api/emissions/v8"
	emissionsv9 "github.com/allora-network/allora-chain/x/emissions/api/emissions/v9"
	emissionsv10 "github.com/allora-network/allora-chain/x/emissions/types"
)

var (
	grpcCodec   encoding.Codec
	cosmosCodec *cosmoscodec.ProtoCodec
	registry    = codectypes.NewInterfaceRegistry()
)

func init() {
	registerFuncs := []func(codectypes.InterfaceRegistry){
		upgradetypes.RegisterInterfaces,
		authtypes.RegisterInterfaces,
		banktypes.RegisterInterfaces,
		circuittypes.RegisterInterfaces,
		consensustypes.RegisterInterfaces,
		evidencetypes.RegisterInterfaces,
		feemarkettypes.RegisterInterfaces,
		distributiontypes.RegisterInterfaces,
		slashingtypes.RegisterInterfaces,
		stakingtypes.RegisterInterfaces,
		authz.RegisterInterfaces,
		feegrant.RegisterInterfaces,
		govv1types.RegisterInterfaces,
		govv1beta1types.RegisterInterfaces,
		paramsproposal.RegisterInterfaces,
		stdtypes.RegisterInterfaces,
		cosmossdktypes.RegisterInterfaces,
		txtypes.RegisterInterfaces,
		ibcfeetypes.RegisterInterfaces,
		icacontrollertypes.RegisterInterfaces,
		icahosttypes.RegisterInterfaces,
		icatypes.RegisterInterfaces,
		ibctransfertypes.RegisterInterfaces,
		ibcclient.RegisterInterfaces,
		ibcconnection.RegisterInterfaces,
		ibcchannel.RegisterInterfaces,
		ibclightclient.RegisterInterfaces,
		mintv1beta1.RegisterInterfaces,
		mintv2.RegisterInterfaces,
		mintv5.RegisterInterfaces,
		emissionsv2.RegisterInterfaces,
		emissionsv3.RegisterInterfaces,
		emissionsv4.RegisterInterfaces,
		emissionsv5.RegisterInterfaces,
		emissionsv6.RegisterInterfaces,
		emissionsv7.RegisterInterfaces,
		emissionsv8.RegisterInterfaces,
		emissionsv9.RegisterInterfaces,
		emissionsv10.RegisterInterfaces,
	}
	for _, register := range registerFuncs {
		register(registry)
	}
	registerV9TypedEvents()
	cosmosCodec = cosmoscodec.NewProtoCodec(registry)
	grpcCodec = cosmosCodec.GRPCCodec()
}

func GRPCCodec() encoding.Codec {
	return grpcCodec
}

func CosmosCodec() *cosmoscodec.ProtoCodec {
	return cosmosCodec
}

type Codec struct {
	*cosmoscodec.ProtoCodec
}

func NewCodec() *Codec {
	return &Codec{cosmosCodec}
}

// untypedDecodeEvents lists event types that resolve in the proto registry but
// cannot be decoded through their proto definition. The legacy v9
// EventValueBundle carries `one_out_inferer_forecaster_values` as a 2-D array
// on the wire while the pulsar-generated Go type declares it as
// `repeated string` (the DecArray customtype is invisible to protojson), so
// protojson rejects the nested array. Every v9 event that embeds the bundle
// fails the same way: the network loss/inference events and the reputer
// payload. Callers must treat these as untyped and keep the raw attribute JSON.
// The v10 gogo types decode fine: the gogo jsonpb path honours the DecArray
// customtype's UnmarshalJSON.
var untypedDecodeEvents = map[string]struct{}{
	"emissions.v9.EventNetworkLossSet":                    {},
	"emissions.v9.EventNetworkInferences":                 {},
	"emissions.v9.EventOutlierResistantNetworkInferences": {},
	"emissions.v9.EventInsertReputerPayload":              {},
	"emissions.v9.EventValueBundle":                       {},
}

// cosmos-sdk adds framing attributes as raw strings rather than JSON values.
// The typed decoder must exclude mode because its unquoted value is invalid
// JSON; unknown attributes are otherwise ignored.
const (
	attrKeyMode     = "mode"
	attrKeyMsgIndex = "msg_index"
)

func isFramingAttr(key string) bool {
	return key == attrKeyMode || key == attrKeyMsgIndex
}

// IsTypedEvent reports whether the event can be decoded into its registered
// proto message. Types in untypedDecodeEvents are registered but undecodable
// and are reported as untyped so callers fall through to raw attribute JSON.
func (c *Codec) IsTypedEvent(event *abcitypes.Event) bool {
	if _, undecodable := untypedDecodeEvents[event.Type]; undecodable {
		return false
	}
	return proto.MessageType(event.Type) != nil
}

// ParseTypedEvent decodes an ABCI event into its registered proto message. The
// input event is not mutated.
//
// It replaces cosmossdktypes.ParseTypedEvent because that path funnels every
// message through gogoproto's jsonpb.Unmarshaler, which (gogoproto v1.7.x,
// jsonpb/jsonpb.go ~L792) maps AllowUnknownFields onto protojson's AllowPartial
// rather than DiscardUnknown for protov2 (pulsar) messages. The legacy
// emissions v2–v9 events are pulsar-generated, and baseapp appends a
// `msg_index` attribute to every event emitted while executing a tx message,
// so every legacy typed tx event failed with `unknown field "msg_index"`.
// Unknown attributes (msg_index and any future additions) are kept in the
// input and ignored by the decoder on both the protov2 and gogo paths.
func (c *Codec) ParseTypedEvent(event *abcitypes.Event) (proto.Message, error) {
	if len(event.Attributes) == 0 {
		return nil, errors.New("event has no attributes")
	}
	if _, undecodable := untypedDecodeEvents[event.Type]; undecodable {
		return nil, errors.Errorf("event type %q is not typed-decodable; use ParseUntypedEvent", event.Type)
	}

	concreteGoType := proto.MessageType(event.Type)
	if concreteGoType == nil {
		return nil, errors.Errorf("failed to retrieve the message of type %q", event.Type)
	}

	var value reflect.Value
	if concreteGoType.Kind() == reflect.Ptr {
		value = reflect.New(concreteGoType.Elem())
	} else {
		value = reflect.Zero(concreteGoType)
	}
	protoMsg, ok := value.Interface().(proto.Message)
	if !ok {
		return nil, errors.Errorf("%q does not implement proto.Message", event.Type)
	}

	attrMap := make(map[string]json.RawMessage, len(event.Attributes))
	for _, attr := range event.Attributes {
		if attr.Key == attrKeyMode {
			continue
		}
		// EmitTypedEvent builds attributes from a JSON object, so a typed event
		// never carries a key twice; a duplicate means the event was corrupted
		// upstream (e.g. a caller grafting attributes) and must not be decoded
		// last-wins.
		if _, dup := attrMap[attr.Key]; dup {
			return nil, errors.Errorf("event %q has duplicate attribute key %q", event.Type, attr.Key)
		}
		attrMap[attr.Key] = json.RawMessage(attr.Value)
	}
	attrBytes, err := json.Marshal(attrMap)
	if err != nil {
		return nil, errors.WithMessage(err, "failed to marshal event attributes")
	}

	if msgV2, ok := protoMsg.(protov2.Message); ok {
		err = protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(attrBytes, msgV2)
	} else {
		err = (&jsonpb.Unmarshaler{AllowUnknownFields: true}).Unmarshal(bytes.NewReader(attrBytes), protoMsg)
	}
	if err != nil {
		return nil, errors.WithMessagef(err, "failed to parse typed event %q", event.Type)
	}

	return protoMsg, nil
}

// ParseUntypedEvent returns an event's attributes as a JSON object. Dotted
// proto-message types keep valid JSON attribute values as raw JSON. Bare event
// types and cosmos-sdk framing attributes keep their string representation.
func (c *Codec) ParseUntypedEvent(event *abcitypes.Event) (json.RawMessage, error) {
	if !strings.Contains(event.Type, ".") {
		attrMap := make(map[string]string, len(event.Attributes))
		for _, attr := range event.Attributes {
			attrMap[attr.Key] = attr.Value
		}
		attrBytes, err := json.Marshal(attrMap)
		if err != nil {
			return nil, err
		}
		return attrBytes, nil
	}

	attrMap := make(map[string]json.RawMessage, len(event.Attributes))
	for _, attr := range event.Attributes {
		if !isFramingAttr(attr.Key) && json.Valid([]byte(attr.Value)) {
			attrMap[attr.Key] = json.RawMessage(attr.Value)
			continue
		}
		value, err := json.Marshal(attr.Value)
		if err != nil {
			return nil, errors.Wrapf(err, "failed to marshal attribute %q", attr.Key)
		}
		attrMap[attr.Key] = value
	}
	attrBytes, err := json.Marshal(attrMap)
	if err != nil {
		return nil, errors.Wrap(err, "failed to marshal event attributes")
	}
	return attrBytes, nil
}

func (c *Codec) ParseTx(txBytes []byte) (*txtypes.Tx, error) {
	var txMsg txtypes.Tx
	err := c.Unmarshal(txBytes, &txMsg)
	if err != nil {
		return nil, errors.WithMessage(err, "failed to unmarshal txBytes")
	}
	return &txMsg, nil
}

func (c *Codec) ParseTxMessages(messages []*codectypes.Any) ([]proto.Message, error) {
	var parsedMessages []proto.Message
	var parseErrors []error
	for _, msgAny := range messages {
		msg, err := c.ParseTxMessage(msgAny)
		if err != nil {
			parseErrors = append(parseErrors, err)
			continue
		}
		parsedMessages = append(parsedMessages, msg)
	}
	if len(parseErrors) > 0 {
		return parsedMessages, errors.WithMessage(errors.Join(parseErrors...), "failed to parse some messages")
	}
	return parsedMessages, nil
}

func (c *Codec) ParseTxMessage(message *codectypes.Any) (proto.Message, error) {
	var msg cosmossdktypes.Msg
	err := c.UnpackAny(message, &msg)
	if err != nil {
		return nil, errors.WithMessage(err, "failed to unpack any")
	}
	return msg, nil
}

var v9TypedEvents = []proto.Message{
	&emissionsv9.EventScoresSet{},
	&emissionsv9.EventRewardsSettled{},
	//	&emissionsv9.EventNetworkLossSet{},  -- typed decoding currently unsupported due to use of multi-D arrays
	//	&emissionsv9.EventNetworkInferences{},  -- typed decoding currently unsupported due to use of multi-D arrays
	//	&emissionsv9.EventOutlierResistantNetworkInferences{},  -- typed decoding currently unsupported due to use of multi-D arrays
	//	&emissionsv9.EventValueBundle{},  -- typed decoding currently unsupported due to use of multi-D arrays
	&emissionsv9.EventInsertInfererPayload{},
	&emissionsv9.EventInsertForecasterPayload{},
	&emissionsv9.EventCreateNewTopic{},
	&emissionsv9.EventTopicUpdated{},
	&emissionsv9.EventAddStake{},
	&emissionsv9.EventRemoveStake{},
	&emissionsv9.EventRequestStakeRemoval{},
	&emissionsv9.EventCancelStakeRemoval{},
	&emissionsv9.EventReputerStakeUpdated{},
	&emissionsv9.EventRewardDelegateStake{},
	&emissionsv9.EventInsertReputerPayload{},
	&emissionsv9.EventReputerRegistered{},
	&emissionsv9.EventWorkerRegistered{},
	&emissionsv9.EventNodeOwnerUpdated{},
	&emissionsv9.EventReputerUnregistered{},
	&emissionsv9.EventWorkerUnregistered{},
	&emissionsv9.EventFundTopic{},
	&emissionsv9.EventParamsSet{},
	&emissionsv9.EventWhitelistAdminAdded{},
	&emissionsv9.EventWhitelistAdminRemoved{},
	&emissionsv9.EventGlobalWhitelistAdded{},
	&emissionsv9.EventGlobalWhitelistRemoved{},
	&emissionsv9.EventGlobalWorkerWhitelistAdded{},
	&emissionsv9.EventGlobalWorkerWhitelistRemoved{},
	&emissionsv9.EventGlobalReputerWhitelistAdded{},
	&emissionsv9.EventGlobalReputerWhitelistRemoved{},
	&emissionsv9.EventGlobalAdminWhitelistAdded{},
	&emissionsv9.EventGlobalAdminWhitelistRemoved{},
	&emissionsv9.EventTopicWorkerWhitelistEnabled{},
	&emissionsv9.EventTopicWorkerWhitelistDisabled{},
	&emissionsv9.EventTopicReputerWhitelistEnabled{},
	&emissionsv9.EventTopicReputerWhitelistDisabled{},
	&emissionsv9.EventTopicCreatorWhitelistAdded{},
	&emissionsv9.EventTopicCreatorWhitelistRemoved{},
	&emissionsv9.EventTopicWorkerWhitelistAdded{},
	&emissionsv9.EventTopicWorkerWhitelistRemoved{},
	&emissionsv9.EventTopicReputerWhitelistAdded{},
	&emissionsv9.EventTopicReputerWhitelistRemoved{},
	&emissionsv9.EventForecastTaskScoreSet{},
	&emissionsv9.EventWorkerLastCommitSet{},
	&emissionsv9.EventReputerLastCommitSet{},
	&emissionsv9.EventTopicRewardsSet{},
	&emissionsv9.EventEMAScoresSet{},
	&emissionsv9.EventListeningCoefficientsSet{},
	&emissionsv9.EventInfererNetworkRegretSet{},
	&emissionsv9.EventForecasterNetworkRegretSet{},
	&emissionsv9.EventNaiveInfererNetworkRegretSet{},
	&emissionsv9.EventTopicInitialRegretSet{},
	&emissionsv9.EventTopicInitialEmaScoreSet{},
	&emissionsv9.EventRegretStdNormSet{},
	&emissionsv9.EventInfererWeightsSet{},
	&emissionsv9.EventForecasterWeightsSet{},
	&emissionsv9.EventPreviousPercentageRewardToStakedReputersSet{},
	&emissionsv9.EventPruneRecords{},
	&emissionsv9.EventDelegateRewardShareUpdated{},
	&emissionsv9.EventDelegateRewardDistributed{},
	&emissionsv9.EventActiveReputersSet{},
	&emissionsv9.EventActiveInferersSet{},
	&emissionsv9.EventActiveForecastersSet{},
	&emissionsv9.EventTopicStatusChanged{},
	&emissionsv9.EventNetworkInferenceInfererWeightsSet{},
	&emissionsv9.EventNetworkInferenceForecasterWeightsSet{},
	&emissionsv9.EventNetworkInferenceInfererRegretsUsedSet{},
	&emissionsv9.EventNetworkInferenceForecasterRegretsUsedSet{},
	&emissionsv9.EventTopicWeightUpdated{},
	&emissionsv9.EventTopicFeeRevenueDripped{},
	&emissionsv9.EventWorkerSubmissionWindowOpened{},
	&emissionsv9.EventWorkerSubmissionWindowClosed{},
	&emissionsv9.EventReputerSubmissionWindowOpened{},
	&emissionsv9.EventReputerSubmissionWindowClosed{},
}

// registerV9TypedEvents registers legacy emissions v9 typed events with the gogo proto registry.
// The v9 pulsar-generated event code exposes descriptors but does not populate the
// name-to-type registry used by sdk.ParseTypedEvent.
func registerV9TypedEvents() {
	for _, event := range v9TypedEvents {
		proto.RegisterType(event, proto.MessageName(event))
	}
}
