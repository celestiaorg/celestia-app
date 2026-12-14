package ante_test

import (
	"strings"
	"testing"

	"github.com/celestiaorg/celestia-app/v13/app/ante"
	zkismtypes "github.com/celestiaorg/celestia-app/v13/x/zkism/types"
	"github.com/stretchr/testify/require"
)

// ismMetadataHex returns hex metadata in the message-id multisig layout that
// carries sigs signatures.
func ismMetadataHex(sigs int) string {
	return "0x" + strings.Repeat("00", ante.MessageIDMultisigHeaderLen+sigs*ante.ISMSignatureLen)
}

func TestProcessMessageSignatures(t *testing.T) {
	tests := []struct {
		name     string
		metadata string
		want     int
	}{
		{name: "empty", metadata: "", want: 0},
		{name: "prefix only", metadata: "0x", want: 0},
		{name: "short header", metadata: "0x" + strings.Repeat("00", ante.MessageIDMultisigHeaderLen-1), want: 0},
		{name: "message-id header only", metadata: ismMetadataHex(0), want: 0},
		{name: "message-id one signature", metadata: ismMetadataHex(1), want: 1},
		{name: "message-id two signatures", metadata: ismMetadataHex(2), want: 2},
		{name: "message-id partial signature fits no layout", metadata: ismMetadataHex(1) + strings.Repeat("00", ante.ISMSignatureLen-1), want: 0},
		{name: "merkle-root header only", metadata: "0x" + strings.Repeat("00", ante.MerkleRootMultisigHeaderLen), want: 0},
		{name: "merkle-root two signatures", metadata: "0x" + strings.Repeat("00", ante.MerkleRootMultisigHeaderLen+2*ante.ISMSignatureLen), want: 2},
		{name: "merkle-root partial signature fits no layout", metadata: "0x" + strings.Repeat("00", ante.MerkleRootMultisigHeaderLen+1), want: 0},
		{name: "zkism merkle proof weighs nothing", metadata: "0x" + strings.Repeat("00", zkismtypes.MerkleProofMetadataBytes), want: 0},
		{name: "no prefix", metadata: strings.Repeat("00", ante.MessageIDMultisigHeaderLen+ante.ISMSignatureLen), want: 1},
		{name: "odd hex length never decodes", metadata: ismMetadataHex(1) + "0", want: 0},
		{name: "invalid hex counts by length", metadata: "0x" + strings.Repeat("zz", ante.MessageIDMultisigHeaderLen+ante.ISMSignatureLen), want: 1},
		{name: "64,000 signatures", metadata: ismMetadataHex(64_000), want: 64_000},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, ante.ProcessMessageSignatures(tc.metadata))
		})
	}
}
