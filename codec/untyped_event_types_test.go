package codec_test

import (
	"sort"
	"strings"
	"testing"

	abcitypes "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/gogoproto/proto"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/allora-network/allora-sdk-go/codec"
)

// chainEventTypeNames returns every emissions and mint event message in the
// cosmos proto and gogoproto registries.
func chainEventTypeNames() []string {
	names := make(map[string]struct{})
	collect := collectEventTypeNames(names)
	protoregistry.GlobalFiles.RangeFiles(collect)
	proto.GogoResolver.RangeFiles(collect)

	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// collectEventTypeNames returns a file visitor that adds the emissions and mint
// event messages declared at the top level of a file to names.
func collectEventTypeNames(names map[string]struct{}) func(protoreflect.FileDescriptor) bool {
	return func(fd protoreflect.FileDescriptor) bool {
		msgs := fd.Messages()
		for i := 0; i < msgs.Len(); i++ {
			name := string(msgs.Get(i).FullName())
			if !strings.HasPrefix(name, "emissions.") && !strings.HasPrefix(name, "mint.") {
				return true
			}
			if !strings.Contains(name, "Event") {
				continue
			}
			names[name] = struct{}{}
		}
		return true
	}
}

// untypedEventTypes returns the chain event names that the SDK codec reports untyped.
func untypedEventTypes(names []string) []string {
	cdc := codec.NewCodec()
	out := make([]string, 0, len(names))
	for _, name := range names {
		ev := &abcitypes.Event{Type: name, Attributes: []abcitypes.EventAttribute{{Key: "k", Value: `"v"`}}}
		if !cdc.IsTypedEvent(ev) {
			out = append(out, name)
		}
	}
	return out
}

func TestCollectEventTypeNames_ScansPastANonEventMessage(t *testing.T) {
	fd, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("emissions/scan_test/events.proto"),
		Package: proto.String("emissions.scantest"),
		Syntax:  proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{
			{Name: proto.String("EventBefore")},
			{Name: proto.String("Helper")},
			{Name: proto.String("EventAfter")},
		},
	}, nil)
	require.NoError(t, err)

	names := make(map[string]struct{})
	require.True(t, collectEventTypeNames(names)(fd))
	require.Equal(t, map[string]struct{}{
		"emissions.scantest.EventBefore": {},
		"emissions.scantest.EventAfter":  {},
	}, names)
}

func TestUntypedEventTypes_AreTheOnesTheUntypedPathWrites(t *testing.T) {
	names := chainEventTypeNames()
	require.Equal(t, chainEventTypesPinned, names)
	require.Equal(t, untypedEventTypesPinned, untypedEventTypes(names))
}
