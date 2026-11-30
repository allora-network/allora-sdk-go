package codec_test

import (
	"sort"
	"strings"
	"testing"

	abcitypes "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/gogoproto/proto"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/allora-network/allora-sdk-go/codec"
)

// chainEventTypeNames returns every emissions and mint event message in the
// cosmos proto and gogoproto registries.
func chainEventTypeNames() []string {
	names := make(map[string]struct{})
	collect := func(fd protoreflect.FileDescriptor) bool {
		msgs := fd.Messages()
		for i := 0; i < msgs.Len(); i++ {
			name := string(msgs.Get(i).FullName())
			if !strings.HasPrefix(name, "emissions.") && !strings.HasPrefix(name, "mint.") {
				return true
			}
			if !strings.Contains(name, "Event") {
				return true
			}
			names[name] = struct{}{}
		}
		return true
	}
	protoregistry.GlobalFiles.RangeFiles(collect)
	proto.GogoResolver.RangeFiles(collect)

	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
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

func TestUntypedEventTypes_AreTheOnesTheUntypedPathWrites(t *testing.T) {
	names := chainEventTypeNames()
	require.Equal(t, chainEventTypesPinned, names)
	require.Equal(t, untypedEventTypesPinned, untypedEventTypes(names))
}
