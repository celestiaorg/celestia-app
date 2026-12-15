package ante_test

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/bcp-innovations/hyperlane-cosmos/util"
	ismtypes "github.com/bcp-innovations/hyperlane-cosmos/x/core/01_interchain_security/types"
<<<<<<< HEAD
	hyperlanetypes "github.com/bcp-innovations/hyperlane-cosmos/x/core/types"
	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/app/ante"
	"github.com/celestiaorg/celestia-app/v12/app/encoding"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
=======
	"github.com/celestiaorg/celestia-app/v13/app/ante"
>>>>>>> f26453a (fix(ante)!: [high] move ISM signature recovery gas to hyperlane-cosmos (#8952))
	"github.com/stretchr/testify/require"
)

// maxFuzzISMSignatures bounds structured metadata so each input stays cheap.
const maxFuzzISMSignatures = 512

// recoveredISMSignatures returns the most signatures either hyperlane multisig
// ISM would recover from metadata: the mailbox hex-decodes it with
// util.DecodeEthHex and the ISM then parses the bytes with its own layout. It
// returns 0 when no layout decodes.
func recoveredISMSignatures(metadata string) int {
	raw, err := util.DecodeEthHex(metadata)
	if err != nil {
		return 0
	}
	recovered := 0
	if m, err := ismtypes.NewMessageIdMultisigMetadata(raw); err == nil {
		recovered = max(recovered, len(m.Signatures))
	}
	if m, err := ismtypes.NewMerkleRootMultisigMetadata(raw); err == nil {
		recovered = max(recovered, len(m.Signatures))
	}
	return recovered
}

// ismFuzzMetadata builds hex metadata from fuzz choices: a multisig layout
// header with sigs signatures followed by extra bytes, or extra alone, under
// one of several prefixes and letter cases.
func ismFuzzMetadata(layout uint8, sigs uint16, extra []byte) string {
	var header int
	switch layout % 3 {
	case 0:
		header = ante.MessageIDMultisigHeaderLen
	case 1:
		header = ante.MerkleRootMultisigHeaderLen
	}
	body := make([]byte, header+int(sigs%maxFuzzISMSignatures)*ante.ISMSignatureLen, header+int(sigs%maxFuzzISMSignatures)*ante.ISMSignatureLen+len(extra))
	for i := range body {
		body[i] = byte(i)
	}
	encoded := hex.EncodeToString(append(body, extra...))
	if layout&4 != 0 {
		encoded = strings.ToUpper(encoded)
	}
	switch (layout >> 3) % 5 {
	case 0:
		return "0x" + encoded
	case 1:
		return encoded
	case 2:
		return "0X" + encoded
	case 3:
		return "0x0x" + encoded
	default:
		return encoded + "0"
	}
}

// FuzzISMSignatureWeight checks that ProcessMessageSignatures never undercounts
// the signatures a flat multisig ISM recovers. The per-block MaxISMSignatures
// budget relies on it being an upper bound on the signatures the mailbox passes
// to signature recovery. Structured metadata covers both multisig layouts,
// partial signatures, prefixes and letter case; arbitrary strings cover
// everything else.
func FuzzISMSignatureWeight(f *testing.F) {
	for layout := range uint8(40) {
		for _, sigs := range []uint16{0, 1, 2, 7} {
			f.Add("", layout, sigs, []byte{})
		}
		f.Add("", layout, uint16(3), make([]byte, ante.ISMSignatureLen-1))
		f.Add("", layout, uint16(1), make([]byte, ante.MerkleRootMultisigHeaderLen-ante.MessageIDMultisigHeaderLen))
	}
	f.Add("0x"+strings.Repeat("ab", ante.MessageIDMultisigHeaderLen+ante.ISMSignatureLen), uint8(0), uint16(0), []byte{})
	f.Add("0xzz", uint8(0), uint16(0), []byte{})
	f.Add("0x", uint8(0), uint16(0), []byte{})

	f.Fuzz(func(t *testing.T, arbitrary string, layout uint8, sigs uint16, extra []byte) {
		if len(arbitrary) > 1<<17 || len(extra) > 1<<12 {
			return
		}
		for _, metadata := range []string{arbitrary, ismFuzzMetadata(layout, sigs, extra)} {
			counted := ante.ProcessMessageSignatures(metadata)
			recovered := recoveredISMSignatures(metadata)
			require.GreaterOrEqualf(t, counted, recovered, "ante counts fewer signatures than hyperlane recovers (metadata length %d)", len(metadata))
		}
	})
}
