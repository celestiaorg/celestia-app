package fibre_test

import (
	"encoding/hex"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v12/fibre"
	"github.com/celestiaorg/go-square/v4/share"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

// goldenPromise is a fixed promise whose sign bytes and hash were computed
// before PaymentPromise.SignerAddress existed.
func goldenPromise() *fibre.PaymentPromise {
	priv := secp256k1.GenPrivKeyFromSecret([]byte("fibre golden promise"))
	return &fibre.PaymentPromise{
		ChainID:           "test-chain-1",
		Height:            12345,
		Namespace:         share.MustNewV0Namespace([]byte("golden")),
		UploadSize:        1024,
		Commitment:        fibre.Commitment{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32},
		CreationTimestamp: time.Unix(1_700_000_000, 0).UTC(),
		SignerKey:         priv.PubKey().(*secp256k1.PubKey),
		Signature:         make([]byte, 64),
	}
}

// TestPaymentPromiseWithoutSignerAddressUnchanged checks that a promise
// without a signer address has the sign bytes and hash it had before the
// field existed.
func TestPaymentPromiseWithoutSignerAddressUnchanged(t *testing.T) {
	p := goldenPromise()
	signBytes, err := p.SignBytes()
	require.NoError(t, err)
	require.Equal(t, "434f4d45543a3a5241575f42595445533a3a5349474e9a010a0c746573742d636861696e2d31127d03ddcc0329082f1e2841f9caca6122ff1de902251b34cc9aa2fb64318c57f87b2c0000000000000000000000000000000000000000000000676f6c64656e000004000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20000000000000000000003039010000000edce5e80000000000ffff1a0b66696272652f70703a7630", hex.EncodeToString(signBytes))
	hash, err := p.Hash()
	require.NoError(t, err)
	require.Equal(t, "5b3f2ddbcdfce57b6fc13c30db248dfc42a6c08ea9bfff0d05030e5f840ae2b8", hex.EncodeToString(hash))
}

func TestPaymentPromiseSignerAddress(t *testing.T) {
	addr := sdk.AccAddress(secp256k1.GenPrivKey().PubKey().Address())
	legacy, err := goldenPromise().SignBytes()
	require.NoError(t, err)

	withAddr := goldenPromise()
	withAddr.SignerAddress = addr.String()
	signBytes, err := withAddr.SignBytes()
	require.NoError(t, err)
	require.NotEqual(t, legacy, signBytes, "the signer address must be signed")

	other := goldenPromise()
	other.SignerAddress = sdk.AccAddress(secp256k1.GenPrivKey().PubKey().Address()).String()
	otherBytes, err := other.SignBytes()
	require.NoError(t, err)
	require.NotEqual(t, signBytes, otherBytes)

	// The address survives a protobuf round trip and keeps the sign bytes.
	data, err := withAddr.MarshalBinary()
	require.NoError(t, err)
	var decoded fibre.PaymentPromise
	require.NoError(t, decoded.UnmarshalBinary(data))
	require.Equal(t, withAddr.SignerAddress, decoded.SignerAddress)
	decodedBytes, err := decoded.SignBytes()
	require.NoError(t, err)
	require.Equal(t, signBytes, decodedBytes)
}

func TestPaymentPromiseSignerAddressValidate(t *testing.T) {
	priv := secp256k1.GenPrivKeyFromSecret([]byte("fibre golden promise"))
	sign := func(p *fibre.PaymentPromise) {
		signBytes, err := p.SignBytes()
		require.NoError(t, err)
		p.Signature, err = priv.Sign(signBytes)
		require.NoError(t, err)
	}

	p := goldenPromise()
	p.SignerAddress = sdk.AccAddress(secp256k1.GenPrivKey().PubKey().Address()).String()
	sign(p)
	require.NoError(t, p.Validate())

	// A signature over the promise without the address does not cover it.
	// (Sign bytes are cached, so the address goes on a fresh copy.)
	legacy := goldenPromise()
	sign(legacy)
	unsigned := goldenPromise()
	unsigned.Signature = legacy.Signature
	unsigned.SignerAddress = p.SignerAddress
	require.ErrorContains(t, unsigned.Validate(), "signature verification failed")

	for _, bad := range []string{"not-an-address", "celestia1" + string(make([]byte, 100))} {
		p := goldenPromise()
		p.SignerAddress = bad
		p.Signature = make([]byte, 64)
		require.ErrorContains(t, p.Validate(), "invalid signer address")
	}
}
