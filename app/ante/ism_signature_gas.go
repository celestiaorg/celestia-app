package ante

import (
	"strings"
)

// Multisig ISM metadata is a header followed by whole 65-byte signatures; any
// other length is rejected before a key is recovered.
const (
	MessageIDMultisigHeaderLen  = 68
	MerkleRootMultisigHeaderLen = 1096
	ISMSignatureLen             = 65
)

// ProcessMessageSignatures bounds the keys a multisig ISM recovers for a
// MsgProcessMessage from its hex metadata length alone, for the per-block
// MaxISMSignatures count. Metadata that fits neither multisig layout, such as a
// ZK ISM merkle proof or aggregation ISM metadata, weighs zero. Execution gas,
// charged by hyperlane-cosmos before every recovery, bounds those.
func ProcessMessageSignatures(metadata string) int {
	hexLen := len(strings.TrimPrefix(metadata, "0x"))
	if hexLen%2 != 0 {
		return 0
	}
	metadataLen := hexLen / 2
	for _, headerLen := range []int{MessageIDMultisigHeaderLen, MerkleRootMultisigHeaderLen} {
		if metadataLen >= headerLen && (metadataLen-headerLen)%ISMSignatureLen == 0 {
			return (metadataLen - headerLen) / ISMSignatureLen
		}
	}
	return 0
}
