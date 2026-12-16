package fibre_test

import (
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v13/fibre"
	"github.com/celestiaorg/celestia-app/v13/fibre/validator"
	"github.com/cometbft/cometbft/crypto/ed25519"
	"github.com/cometbft/cometbft/crypto/mldsa65"
	core "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	"github.com/stretchr/testify/require"
)

// makePaymentPromise creates a test [fibre.PaymentPromise] with the given private key.
func makePaymentPromise(t *testing.T, privKey *secp256k1.PrivKey) *fibre.PaymentPromise {
	t.Helper()
	return &fibre.PaymentPromise{
		ChainID:     "test-chain-1",
		Height:      12345,
		Namespace:   testNamespace,
		UploadSize:  1024,
		BlobVersion: 0,
		Commitment: fibre.Commitment{
			1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16,
			17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32,
		},
		CreationTimestamp: time.Now().UTC().Truncate(time.Second),
		SignerKey:         privKey.PubKey().(*secp256k1.PubKey),
	}
}

func TestPaymentPromise(t *testing.T) {
	t.Run("MarshalUnmarshalBinary", func(t *testing.T) {
		privKey := secp256k1.GenPrivKey()
		original := makePaymentPromise(t, privKey)

		// Sign with a dummy hash for testing
		sig, err := privKey.Sign(make([]byte, 32))
		require.NoError(t, err)
		original.Signature = sig

		// Marshal
		data, err := original.MarshalBinary()
		require.NoError(t, err)

		// Unmarshal
		var decoded fibre.PaymentPromise
		require.NoError(t, decoded.UnmarshalBinary(data))

		// Verify all fields match
		require.Equal(t, original.SignerKey, decoded.SignerKey)
		require.Equal(t, original.ChainID, decoded.ChainID)
		require.Equal(t, original.Namespace, decoded.Namespace)
		require.Equal(t, original.UploadSize, decoded.UploadSize)
		require.Equal(t, original.Commitment, decoded.Commitment)
		require.Equal(t, original.BlobVersion, decoded.BlobVersion)
		require.True(t, decoded.CreationTimestamp.Equal(original.CreationTimestamp))
		require.Equal(t, original.Signature, decoded.Signature)
		require.Equal(t, original.Height, decoded.Height)

		// Verify roundtrip produces identical bytes
		data2, err := decoded.MarshalBinary()
		require.NoError(t, err)
		require.Equal(t, data, data2)
	})

	t.Run("SigningRoundtrip", func(t *testing.T) {
		privKey := secp256k1.GenPrivKey()
		pp := makePaymentPromise(t, privKey)

		// Verify key matches
		require.Equal(t, privKey.PubKey().(*secp256k1.PubKey), pp.SignerKey)

		// Sign the payment promise
		signBytes, err := pp.SignBytes()
		require.NoError(t, err)

		signature, err := privKey.Sign(signBytes)
		require.NoError(t, err)
		pp.Signature = signature

		// Marshal and unmarshal
		data, err := pp.MarshalBinary()
		require.NoError(t, err)

		var decoded fibre.PaymentPromise
		require.NoError(t, decoded.UnmarshalBinary(data))

		// Validate the decoded promise
		require.NoError(t, decoded.Validate())

		// Verify signature verification works on decoded promise
		decodedSignBytes, err := decoded.SignBytes()
		require.NoError(t, err)
		require.Equal(t, signBytes, decodedSignBytes)
		require.True(t, decoded.SignerKey.VerifySignature(decodedSignBytes, decoded.Signature))
	})

	t.Run("Validate", func(t *testing.T) {
		privKey := secp256k1.GenPrivKey()
		pp := makePaymentPromise(t, privKey)

		// Sign the payment promise
		signBytes, err := pp.SignBytes()
		require.NoError(t, err)
		signature, err := privKey.Sign(signBytes)
		require.NoError(t, err)
		pp.Signature = signature

		// Valid promise should pass validation
		require.NoError(t, pp.Validate())

		t.Run("NilSignerKey", func(t *testing.T) {
			invalidPP := makePaymentPromise(t, privKey)
			invalidPP.Signature = signature
			invalidPP.SignerKey = nil
			require.EqualError(t, invalidPP.Validate(), "signer key must be 33 bytes, got 0")
		})

		t.Run("WrongSizeSignerKey", func(t *testing.T) {
			invalidPP := makePaymentPromise(t, privKey)
			invalidPP.Signature = signature
			invalidPP.SignerKey = &secp256k1.PubKey{Key: []byte{1, 2, 3}}
			require.EqualError(t, invalidPP.Validate(), "signer key must be 33 bytes, got 3")
		})

		t.Run("EmptyChainID", func(t *testing.T) {
			invalidPP := makePaymentPromise(t, privKey)
			invalidPP.Signature = signature
			invalidPP.ChainID = ""
			require.EqualError(t, invalidPP.Validate(), "chain id must not be empty")
		})

		t.Run("ChainIDTooLong", func(t *testing.T) {
			invalidPP := makePaymentPromise(t, privKey)
			invalidPP.Signature = signature
			invalidPP.ChainID = string(make([]byte, 21))
			require.EqualError(t, invalidPP.Validate(), "chain id length 21 exceeds maximum 20")
		})

		t.Run("ZeroUploadSize", func(t *testing.T) {
			invalidPP := makePaymentPromise(t, privKey)
			invalidPP.Signature = signature
			invalidPP.UploadSize = 0
			require.EqualError(t, invalidPP.Validate(), "upload size must be positive")
		})

		t.Run("ZeroTimestamp", func(t *testing.T) {
			invalidPP := makePaymentPromise(t, privKey)
			invalidPP.Signature = signature
			invalidPP.CreationTimestamp = time.Time{}
			require.EqualError(t, invalidPP.Validate(), "creation timestamp must not be zero")
		})

		t.Run("WrongSignatureLength", func(t *testing.T) {
			invalidPP := makePaymentPromise(t, privKey)
			invalidPP.Signature = make([]byte, 32)
			require.EqualError(t, invalidPP.Validate(), "signature must be 64 bytes, got 32")
		})

		t.Run("ZeroHeight", func(t *testing.T) {
			invalidPP := makePaymentPromise(t, privKey)
			invalidPP.Signature = signature
			invalidPP.Height = 0
			require.EqualError(t, invalidPP.Validate(), "height must be positive, got 0")
		})

		t.Run("InvalidSignature", func(t *testing.T) {
			invalidPP := makePaymentPromise(t, privKey)
			invalidPP.Signature = make([]byte, 64) // Invalid signature
			require.EqualError(t, invalidPP.Validate(), "signature verification failed")
		})

		t.Run("WrongKey", func(t *testing.T) {
			wrongPrivKey := secp256k1.GenPrivKey()
			wrongKeyPP := makePaymentPromise(t, wrongPrivKey)
			wrongKeyPP.Signature = signature // Using signature from different key
			require.EqualError(t, wrongKeyPP.Validate(), "signature verification failed")

			// Sign with correct key should work
			wrongSignBytes, err := wrongKeyPP.SignBytes()
			require.NoError(t, err)
			wrongSignature, err := wrongPrivKey.Sign(wrongSignBytes)
			require.NoError(t, err)
			wrongKeyPP.Signature = wrongSignature
			require.NoError(t, wrongKeyPP.Validate())
		})
	})
}

func TestNilSignerKey(t *testing.T) {
	pp := &fibre.PaymentPromise{
		ChainID:           "test-chain-1",
		Height:            12345,
		Namespace:         testNamespace,
		UploadSize:        1024,
		CreationTimestamp: time.Now().UTC().Truncate(time.Second),
	}

	t.Run("ToProto", func(t *testing.T) {
		_, err := pp.ToProto()
		require.Error(t, err)
		require.Contains(t, err.Error(), "signer key must not be nil")
	})

	t.Run("MarshalBinary", func(t *testing.T) {
		_, err := pp.MarshalBinary()
		require.Error(t, err)
		require.Contains(t, err.Error(), "signer key must not be nil")
	})

	t.Run("SignBytes", func(t *testing.T) {
		_, err := pp.SignBytes()
		require.Error(t, err)
		require.Contains(t, err.Error(), "signer key must not be nil")
	})
}

func TestValidatorSignPaymentPromise(t *testing.T) {
	signerPrivKey := secp256k1.GenPrivKey()
	pp := makePaymentPromise(t, signerPrivKey)

	signBytes, err := pp.SignBytes()
	require.NoError(t, err)
	signature, err := signerPrivKey.Sign(signBytes)
	require.NoError(t, err)
	pp.Signature = signature

	privVal := core.NewMockPV()
	valSignature, err := fibre.SignPaymentPromiseValidator(pp, privVal)
	require.NoError(t, err)
	require.Len(t, valSignature, ed25519.SignatureSize)
	require.True(t, privVal.PrivKey.PubKey().VerifySignature(signBytes, valSignature))
}

type wrongLengthPV struct {
	core.MockPV
	size int
}

func (pv wrongLengthPV) SignRawBytes(string, string, []byte) ([]byte, error) {
	return make([]byte, pv.size), nil
}

func TestMixedValidatorSignatures(t *testing.T) {
	promise := makePaymentPromise(t, secp256k1.GenPrivKey())
	msg, err := promise.SignBytes()
	require.NoError(t, err)
	key, err := mldsa65.GenPrivKey()
	require.NoError(t, err)
	ed, pq := core.NewMockPV(), core.NewMockPVWithParams(key, false, false)
	set := validator.Set{ValidatorSet: core.NewValidatorSet([]*core.Validator{ed.ExtractIntoValidator(10), pq.ExtractIntoValidator(10)})}
	sigs := set.NewSignatureSet(fibre.DefaultProtocolParams.SafetyThreshold, msg)
	for _, pv := range []core.MockPV{ed, pq} {
		sig, err := fibre.SignPaymentPromiseValidator(promise, pv)
		require.NoError(t, err)
		val := pv.ExtractIntoValidator(10)
		_, err = sigs.Add(val, sig[:len(sig)-1])
		require.Error(t, err)
		_, err = sigs.Add(val, sig)
		require.NoError(t, err)
	}
	ordered, err := sigs.Signatures()
	require.NoError(t, err)
	for i, val := range set.Validators {
		require.True(t, val.PubKey.VerifySignature(msg, ordered[i]))
	}
	for _, pv := range []wrongLengthPV{{ed, mldsa65.SignatureSize}, {pq, ed25519.SignatureSize}} {
		_, err := fibre.SignPaymentPromiseValidator(promise, pv)
		require.ErrorContains(t, err, "invalid signature length")
	}
}
