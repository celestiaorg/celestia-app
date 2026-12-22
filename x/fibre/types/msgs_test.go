package types

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/go-square/v4/share"
	"github.com/cometbft/cometbft/crypto/ed25519"
	"github.com/cometbft/cometbft/crypto/mldsa65"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/stretchr/testify/require"
)

func TestMsgDepositToEscrowValidateBasic(t *testing.T) {
	// Derive the address at runtime so the test works regardless of whether
	// another test file in this binary sets the global bech32 prefix.
	signer := sdk.AccAddress(bytes.Repeat([]byte{0x01}, 20)).String()
	oneCoin := sdk.NewCoin("utia", math.NewInt(1))
	zeroCoin := sdk.NewCoin("utia", math.NewInt(0))
	// negativeCoin does not use sdk.NewCoin because sdk.NewCoin panics if the amount is negative.
	negativeCoin := sdk.Coin{Denom: "utia", Amount: math.NewInt(-100)}

	type testCase struct {
		name    string
		msg     MsgDepositToEscrow
		wantErr error
	}
	testCases := []testCase{
		{
			name: "valid message",
			msg: MsgDepositToEscrow{
				Signer: signer,
				Amount: oneCoin,
			},
			wantErr: nil,
		},
		{
			name: "invalid signer address",
			msg: MsgDepositToEscrow{
				Signer: "invalid-address",
				Amount: oneCoin,
			},
			wantErr: sdkerrors.ErrInvalidAddress,
		},
		{
			name: "empty signer address",
			msg: MsgDepositToEscrow{
				Signer: "",
				Amount: oneCoin,
			},
			wantErr: sdkerrors.ErrInvalidAddress,
		},
		{
			name: "zero amount",
			msg: MsgDepositToEscrow{
				Signer: signer,
				Amount: zeroCoin,
			},
			wantErr: sdkerrors.ErrInvalidCoins,
		},
		{
			name: "negative coin",
			msg: MsgDepositToEscrow{
				Signer: signer,
				Amount: negativeCoin,
			},
			wantErr: sdkerrors.ErrInvalidCoins,
		},
		{
			name: "non-bond denom",
			msg: MsgDepositToEscrow{
				Signer: signer,
				Amount: sdk.NewCoin("hyperlane/foo", math.NewInt(1)),
			},
			wantErr: sdkerrors.ErrInvalidCoins,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.msg.ValidateBasic()
			if tc.wantErr != nil {
				require.Error(t, err)
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestMsgRequestWithdrawalValidateBasic(t *testing.T) {
	// Derive the address at runtime so the test works regardless of whether
	// another test file in this binary sets the global bech32 prefix.
	signer := sdk.AccAddress(bytes.Repeat([]byte{0x01}, 20)).String()
	oneCoin := sdk.NewCoin("utia", math.NewInt(1))
	zeroCoin := sdk.NewCoin("utia", math.NewInt(0))
	// negativeCoin does not use sdk.NewCoin because sdk.NewCoin panics if the amount is negative.
	negativeCoin := sdk.Coin{Denom: "utia", Amount: math.NewInt(-100)}

	type testCase struct {
		name    string
		msg     MsgRequestWithdrawal
		wantErr error
	}
	testCases := []testCase{
		{
			name: "valid message",
			msg: MsgRequestWithdrawal{
				Signer: signer,
				Amount: oneCoin,
			},
			wantErr: nil,
		},
		{
			name: "invalid signer address",
			msg: MsgRequestWithdrawal{
				Signer: "invalid-address",
				Amount: oneCoin,
			},
			wantErr: sdkerrors.ErrInvalidAddress,
		},
		{
			name: "zero amount",
			msg: MsgRequestWithdrawal{
				Signer: signer,
				Amount: zeroCoin,
			},
			wantErr: sdkerrors.ErrInvalidCoins,
		},
		{
			name: "negative amount",
			msg: MsgRequestWithdrawal{
				Signer: signer,
				Amount: negativeCoin,
			},
			wantErr: sdkerrors.ErrInvalidCoins,
		},
		{
			name: "non-bond denom",
			msg: MsgRequestWithdrawal{
				Signer: signer,
				Amount: sdk.NewCoin("hyperlane/foo", math.NewInt(1)),
			},
			wantErr: sdkerrors.ErrInvalidCoins,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.msg.ValidateBasic()
			if tc.wantErr != nil {
				require.Error(t, err)
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestPaymentPromiseValidateBasic(t *testing.T) {
	signerPublicKey := generatePubKey()
	namespace := generateNamespace(t)
	blobSize := uint32(1000)
	commitment := generateCommitment()
	blobVersion := BlobVersionZero
	creationTimestamp := time.Now()
	signature := bytes.Repeat([]byte{0x01}, PromiseSignatureSize)
	height := int64(100)
	chainId := "test"

	type testCase struct {
		name    string
		msg     PaymentPromise
		wantErr error
	}
	testCases := []testCase{
		{
			name: "valid payment promise",
			msg: PaymentPromise{
				SignerPublicKey:   signerPublicKey,
				Namespace:         namespace,
				BlobSize:          blobSize,
				Commitment:        commitment,
				BlobVersion:       blobVersion,
				CreationTimestamp: creationTimestamp,
				Signature:         signature,
				Height:            height,
				ChainId:           chainId,
			},
			wantErr: nil,
		},
		{
			name: "empty signer public key",
			msg: PaymentPromise{
				SignerPublicKey:   secp256k1.PubKey{},
				Namespace:         namespace,
				BlobSize:          blobSize,
				Commitment:        commitment,
				BlobVersion:       blobVersion,
				CreationTimestamp: creationTimestamp,
				Signature:         signature,
				Height:            height,
				ChainId:           chainId,
			},
			wantErr: sdkerrors.ErrInvalidPubKey,
		},
		{
			name: "empty namespace",
			msg: PaymentPromise{
				SignerPublicKey:   signerPublicKey,
				Namespace:         []byte{},
				BlobSize:          blobSize,
				Commitment:        commitment,
				BlobVersion:       blobVersion,
				CreationTimestamp: creationTimestamp,
				Signature:         signature,
				Height:            height,
				ChainId:           chainId,
			},
			wantErr: sdkerrors.ErrInvalidRequest,
		},
		{
			name: "invalid namespace size",
			msg: PaymentPromise{
				SignerPublicKey:   signerPublicKey,
				Namespace:         []byte{1, 2, 3},
				BlobSize:          blobSize,
				Commitment:        commitment,
				BlobVersion:       blobVersion,
				CreationTimestamp: creationTimestamp,
				Signature:         signature,
				Height:            height,
				ChainId:           chainId,
			},
			wantErr: sdkerrors.ErrInvalidRequest,
		},
		{
			name: "not a valid blob namespace",
			msg: PaymentPromise{
				SignerPublicKey:   signerPublicKey,
				Namespace:         share.TxNamespace.Bytes(),
				BlobSize:          blobSize,
				Commitment:        commitment,
				BlobVersion:       blobVersion,
				CreationTimestamp: creationTimestamp,
				Signature:         signature,
				Height:            height,
				ChainId:           chainId,
			},
			wantErr: sdkerrors.ErrInvalidRequest,
		},
		{
			name: "zero blob size",
			msg: PaymentPromise{
				SignerPublicKey:   signerPublicKey,
				Namespace:         namespace,
				BlobSize:          0,
				Commitment:        commitment,
				BlobVersion:       blobVersion,
				CreationTimestamp: creationTimestamp,
				Signature:         signature,
				Height:            height,
				ChainId:           chainId,
			},
			wantErr: sdkerrors.ErrInvalidRequest,
		},
		{
			name: "invalid commitment size",
			msg: PaymentPromise{
				SignerPublicKey:   signerPublicKey,
				Namespace:         namespace,
				BlobSize:          blobSize,
				Commitment:        []byte{1, 2, 3}, // wrong size
				BlobVersion:       blobVersion,
				CreationTimestamp: creationTimestamp,
				Signature:         signature,
				Height:            height,
				ChainId:           chainId,
			},
			wantErr: sdkerrors.ErrInvalidRequest,
		},
		{
			name: "unsupported blob version",
			msg: PaymentPromise{
				SignerPublicKey:   signerPublicKey,
				Namespace:         namespace,
				BlobSize:          blobSize,
				Commitment:        commitment,
				BlobVersion:       999,
				CreationTimestamp: creationTimestamp,
				Signature:         signature,
				Height:            height,
				ChainId:           chainId,
			},
			wantErr: sdkerrors.ErrInvalidRequest,
		},
		{
			name: "zero height",
			msg: PaymentPromise{
				SignerPublicKey:   signerPublicKey,
				Namespace:         namespace,
				BlobSize:          blobSize,
				Commitment:        commitment,
				BlobVersion:       blobVersion,
				CreationTimestamp: creationTimestamp,
				Signature:         signature,
				Height:            0,
				ChainId:           chainId,
			},
			wantErr: sdkerrors.ErrInvalidRequest,
		},
		{
			name: "empty signature",
			msg: PaymentPromise{
				SignerPublicKey:   signerPublicKey,
				Namespace:         namespace,
				BlobSize:          blobSize,
				Commitment:        commitment,
				BlobVersion:       blobVersion,
				CreationTimestamp: creationTimestamp,
				Signature:         []byte{},
				Height:            height,
				ChainId:           chainId,
			},
			wantErr: sdkerrors.ErrInvalidRequest,
		},
		{
			// secp256k1 verifies the compact form only, so this one could
			// never have been accepted; it is now rejected before any hashing.
			name: "signature of the wrong size",
			msg: PaymentPromise{
				SignerPublicKey:   signerPublicKey,
				Namespace:         namespace,
				BlobSize:          blobSize,
				Commitment:        commitment,
				BlobVersion:       blobVersion,
				CreationTimestamp: creationTimestamp,
				Signature:         bytes.Repeat([]byte{0x01}, PromiseSignatureSize+1),
				Height:            height,
				ChainId:           chainId,
			},
			wantErr: sdkerrors.ErrInvalidRequest,
		},
		{
			name: "chain ID over the maximum",
			msg: PaymentPromise{
				SignerPublicKey:   signerPublicKey,
				Namespace:         namespace,
				BlobSize:          blobSize,
				Commitment:        commitment,
				BlobVersion:       blobVersion,
				CreationTimestamp: creationTimestamp,
				Signature:         signature,
				Height:            height,
				ChainId:           strings.Repeat("c", MaxChainIDSize+1),
			},
			wantErr: sdkerrors.ErrInvalidRequest,
		},
		{
			name: "empty chain ID",
			msg: PaymentPromise{
				SignerPublicKey:   signerPublicKey,
				Namespace:         namespace,
				BlobSize:          blobSize,
				Commitment:        commitment,
				BlobVersion:       blobVersion,
				CreationTimestamp: creationTimestamp,
				Signature:         signature,
				Height:            height,
				ChainId:           "",
			},
			wantErr: sdkerrors.ErrInvalidRequest,
		},
		{
			name: "zero creation timestamp",
			msg: PaymentPromise{
				SignerPublicKey:   signerPublicKey,
				Namespace:         namespace,
				BlobSize:          blobSize,
				Commitment:        commitment,
				BlobVersion:       blobVersion,
				CreationTimestamp: time.Time{}, // zero time
				Signature:         signature,
				Height:            height,
				ChainId:           chainId,
			},
			wantErr: sdkerrors.ErrInvalidRequest,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.msg.ValidateBasic()
			if tc.wantErr != nil {
				require.Error(t, err)
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestValidatorSignatureSize(t *testing.T) {
	require.Equal(t, ed25519.SignatureSize, ValidatorSignatureSize(ed25519.PubKey{}))
	require.Equal(t, mldsa65.SignatureSize, ValidatorSignatureSize(mldsa65.PubKey{}))
	require.Zero(t, ValidatorSignatureSize(nil))
}

func TestMsgPayForFibreValidateBasic(t *testing.T) {
	// Derive the address at runtime so the test works regardless of whether
	// another test file in this binary sets the global bech32 prefix.
	signer := sdk.AccAddress(bytes.Repeat([]byte{0x01}, 20)).String()
	paymentPromise := generatePaymentPromise(t)
	validatorSignatures := [][]byte{bytes.Repeat([]byte{0x01}, 64), bytes.Repeat([]byte{0x02}, 64)}

	type testCase struct {
		name    string
		msg     *MsgPayForFibre
		wantErr error
	}
	testCases := []testCase{
		{
			name: "valid MsgPayForFibre",
			msg: &MsgPayForFibre{
				Signer:              signer,
				PaymentPromise:      paymentPromise,
				ValidatorSignatures: validatorSignatures,
			},
		},
		{
			name: "invalid signer address",
			msg: &MsgPayForFibre{
				Signer:              "invalid-address",
				PaymentPromise:      paymentPromise,
				ValidatorSignatures: validatorSignatures,
			},
			wantErr: sdkerrors.ErrInvalidAddress,
		},
		{
			name: "mixed validator signatures",
			msg: &MsgPayForFibre{
				Signer:              signer,
				PaymentPromise:      paymentPromise,
				ValidatorSignatures: [][]byte{validatorSignatures[0], nil, make([]byte, mldsa65.SignatureSize)},
			},
		},
		{
			name: "oversized ML-DSA signature",
			msg: &MsgPayForFibre{
				Signer:              signer,
				PaymentPromise:      paymentPromise,
				ValidatorSignatures: [][]byte{make([]byte, mldsa65.SignatureSize+1)},
			},
			wantErr: sdkerrors.ErrInvalidRequest,
		},
		{
			name: "no validator signatures",
			msg: &MsgPayForFibre{
				Signer:              signer,
				PaymentPromise:      paymentPromise,
				ValidatorSignatures: [][]byte{},
			},
			wantErr: sdkerrors.ErrInvalidRequest,
		},
		{
			name: "empty validator signature",
			msg: &MsgPayForFibre{
				Signer:              signer,
				PaymentPromise:      paymentPromise,
				ValidatorSignatures: [][]byte{bytes.Repeat([]byte{0x01}, 64), {}},
			},
			wantErr: nil,
		},
		{
			name: "too many validator signatures",
			msg: &MsgPayForFibre{
				Signer:              signer,
				PaymentPromise:      paymentPromise,
				ValidatorSignatures: make([][]byte, appconsts.MaxFibreValidatorSignatures+1),
			},
			wantErr: sdkerrors.ErrInvalidRequest,
		},
		{
			name: "validator signature of wrong size",
			msg: &MsgPayForFibre{
				Signer:              signer,
				PaymentPromise:      paymentPromise,
				ValidatorSignatures: [][]byte{bytes.Repeat([]byte{0x01}, 32)},
			},
			wantErr: sdkerrors.ErrInvalidRequest,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.msg.ValidateBasic()
			if tc.wantErr != nil {
				require.Error(t, err)
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestMsgPaymentPromiseTimeoutValidateBasic(t *testing.T) {
	// Derive the address at runtime so the test works regardless of whether
	// another test file in this binary sets the global bech32 prefix.
	signer := sdk.AccAddress(bytes.Repeat([]byte{0x01}, 20)).String()
	paymentPromise := generatePaymentPromise(t)
	invalidPaymentPromise := generatePaymentPromise(t)
	invalidPaymentPromise.Signature = []byte{}

	type testCase struct {
		name    string
		msg     MsgPaymentPromiseTimeout
		wantErr error
	}

	tests := []testCase{
		{
			name: "valid message",
			msg: MsgPaymentPromiseTimeout{
				Signer:         signer,
				PaymentPromise: paymentPromise,
			},
			wantErr: nil,
		},
		{
			name: "invalid signer address",
			msg: MsgPaymentPromiseTimeout{
				Signer:         "invalid-address",
				PaymentPromise: paymentPromise,
			},
			wantErr: sdkerrors.ErrInvalidAddress,
		},
		{
			name: "invalid payment promise",
			msg: MsgPaymentPromiseTimeout{
				Signer:         signer,
				PaymentPromise: invalidPaymentPromise,
			},
			wantErr: sdkerrors.ErrInvalidRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.msg.ValidateBasic()
			if tt.wantErr != nil {
				require.Error(t, err)
				require.ErrorIs(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestMsgUpdateFibreParamsValidateBasic(t *testing.T) {
	// Derive the address at runtime so the test works regardless of whether
	// another test file in this binary sets the global bech32 prefix.
	authority := sdk.AccAddress(bytes.Repeat([]byte{0x01}, 20)).String()
	params := DefaultParams()
	invalidParams := DefaultParams()
	invalidParams.WithdrawalDelay = 0

	tests := []struct {
		name    string
		msg     MsgUpdateFibreParams
		wantErr error
	}{
		{
			name: "valid message",
			msg: MsgUpdateFibreParams{
				Authority: authority,
				Params:    params,
			},
			wantErr: nil,
		},
		{
			name: "invalid authority address",
			msg: MsgUpdateFibreParams{
				Authority: "invalid-address",
				Params:    params,
			},
			wantErr: sdkerrors.ErrInvalidAddress,
		},
		{
			name: "invalid params",
			msg: MsgUpdateFibreParams{
				Authority: authority,
				Params:    invalidParams,
			},
			wantErr: fmt.Errorf("invalid params"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.msg.ValidateBasic()
			if tt.wantErr != nil {
				require.Error(t, err)
				require.ErrorContains(t, err, tt.wantErr.Error())
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func generateNamespace(t *testing.T) []byte {
	namespace, err := share.NewV0Namespace(bytes.Repeat([]byte{1}, share.NamespaceVersionZeroIDSize))
	require.NoError(t, err)
	return namespace.Bytes()
}

func generateCommitment() []byte {
	commitment := make([]byte, 32)
	for i := range commitment {
		commitment[i] = byte(i)
	}
	return commitment
}

func generatePubKey() secp256k1.PubKey {
	privKey := secp256k1.GenPrivKey()
	pubKey := privKey.PubKey()
	return *pubKey.(*secp256k1.PubKey)
}

func generatePaymentPromise(t *testing.T) PaymentPromise {
	return PaymentPromise{
		SignerPublicKey:   generatePubKey(),
		Namespace:         generateNamespace(t),
		BlobSize:          1000,
		Commitment:        generateCommitment(),
		BlobVersion:       uint32(share.ShareVersionZero),
		CreationTimestamp: time.Now(),
		Signature:         bytes.Repeat([]byte{0x01}, PromiseSignatureSize),
		Height:            100,
		ChainId:           "celestia-test",
	}
}
