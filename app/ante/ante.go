package ante

import (
	circuitante "cosmossdk.io/x/circuit/ante"
	circuitkeeper "cosmossdk.io/x/circuit/keeper"
	txsigning "cosmossdk.io/x/tx/signing"
	"github.com/celestiaorg/celestia-app/v13/pkg/sigcache"
	blobante "github.com/celestiaorg/celestia-app/v13/x/blob/ante"
	blob "github.com/celestiaorg/celestia-app/v13/x/blob/keeper"
	fibreante "github.com/celestiaorg/celestia-app/v13/x/fibre/ante"
	minfeekeeper "github.com/celestiaorg/celestia-app/v13/x/minfee/keeper"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/auth/ante"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	ibcante "github.com/cosmos/ibc-go/v8/modules/core/ante"
	ibckeeper "github.com/cosmos/ibc-go/v8/modules/core/keeper"
)

// FibreKeeper is what the fibre decorators need from the fibre keeper.
type FibreKeeper interface {
	fibreante.FibreKeeper
	fibreante.FibrePromiseKeeper
}

func NewAnteHandler(
	accountKeeper ante.AccountKeeper,
	bankKeeper authtypes.BankKeeper,
	blobKeeper blob.Keeper,
	feegrantKeeper ante.FeegrantKeeper,
	signModeHandler *txsigning.HandlerMap,
	sigGasConsumer ante.SignatureVerificationGasConsumer,
	channelKeeper *ibckeeper.Keeper,
	minfeeKeeper *minfeekeeper.Keeper,
	circuitkeeper *circuitkeeper.Keeper,
	paramFilters map[string]ParamFilter,
	fibreKeeper FibreKeeper,
	mlDsaParams MlDsaParams,
	cdc codec.Codec,
	sigCache *sigcache.Cache,
	sdkMessageCounter SDKMessageCounter,
	pendingNextSequence PendingNextSequenceFn,
) sdk.AnteHandler {
	return sdk.ChainAnteDecorators(
		// Wraps the panic with the string format of the transaction
		NewHandlePanicDecorator(),
		// Set up the context with a gas meter.
		// Must be called before gas consumption occurs in any other decorator.
		ante.NewSetUpContextDecorator(),
		// Ensure that the tx does not contain any messages that are disabled by the circuit breaker.
		circuitante.NewCircuitBreakerDecorator(circuitkeeper),
		// Ensure the tx does not contain messages that can never succeed with
		// this app's configuration, also inside MsgExec or MsgSubmitProposal.
		NewUnsupportedMsgDecorator(),
		// Ensure the tx does not contain any extension options.
		ante.NewExtensionOptionsDecorator(nil),
		// Ensure the tx passes ValidateBasic.
		ante.NewValidateBasicDecorator(),
		// Ensure the tx has not reached a height timeout.
		ante.NewTxTimeoutHeightDecorator(),
		// Ensure the tx memo <= max memo characters.
		ante.NewValidateMemoDecorator(accountKeeper),
		// Ensure the tx's gas limit is > the gas consumed based on the tx size.
		// Side effect: consumes gas from the gas meter.
		NewConsumeGasForTxSizeDecorator(accountKeeper),
		// Ensure the feepayer (fee granter or first signer) has enough funds to pay for the tx.
		// Ensure that the tx's gas price is >= the network minimum gas price.
		// Side effect: deducts fees from the fee payer. Sets the tx priority in context.
		ante.NewDeductFeeDecorator(accountKeeper, bankKeeper, feegrantKeeper, ValidateTxFeeWrapper(minfeeKeeper)),
		// Reject a tx that an ML-DSA-65 key authorizes, as a signer, a fee
		// granter or an authz granter, until governance enables ML-DSA-65
		// keys in x/pqaccount.
		NewMlDsaGateDecorator(accountKeeper, mlDsaParams, cdc),
		// Ensure that every signer public key has the length of its type.
		// Contract: must be called before SetPubKeyDecorator, which panics on
		// a wrong-length key.
		NewPubKeySizeDecorator(),
		// Set public keys in the context for fee-payer and all signers.
		// Contract: must be called before all signature verification decorators.
		ante.NewSetPubKeyDecorator(accountKeeper),
		// Ensure that the tx's count of signatures is <= the tx signature limit.
		ante.NewValidateSigCountDecorator(accountKeeper),
		// From app version 14, reject a tx signed by an account that only
		// ECDSA keys control while governance has tripped ECDSAFreezeKey.
		// Contract: must be called after SetPubKeyDecorator, so every signer
		// account has its public key, and after ValidateSigCountDecorator,
		// which bounds the multisig keys it walks.
		NewECDSAFreezeDecorator(circuitkeeper, accountKeeper),
		// Ensure that the tx's gas limit is > the gas consumed based on signature verification.
		// Side effect: consumes gas from the gas meter.
		ante.NewSigGasConsumeDecorator(accountKeeper, sigGasConsumer),
		// When simulating, raise each signer's sequence to its next one if recheck
		// has not rebuilt checkState up to it yet.
		NewSimulateSequenceDecorator(accountKeeper, pendingNextSequence),
		// Ensure that the tx's signatures are valid. For each signature, ensure
		// that the signature's sequence number (a.k.a nonce) matches the
		// account sequence number of the signer.
		// Note: does not consume gas from the gas meter. Skips the curve
		// operation for signatures a previous ante pass already verified.
		NewCachedSigVerificationDecorator(accountKeeper, signModeHandler, sigCache),
		// Reject MsgPayForBlobs, MsgPayForFibre, MsgExec, or MsgSubmitProposal
		// wrapped inside a MsgExec or MsgSubmitProposal.
		NewNestedMsgDecorator(),
		// Charge gas for every message counted against MaxSDKMessages beyond
		// the first, including those MsgExec and ICA packets dispatch.
		// Side effect: consumes gas from the gas meter.
		NewSDKMessageGasDecorator(sdkMessageCounter),
		// Ensure that the tx's gas limit covers the signatures a Hyperlane
		// MsgProcessMessage carries.
		// Note: does not consume gas from the gas meter.
		NewISMSignatureGasDecorator(),
		// Reject multisig ISMs whose validator set exceeds the cap.
		NewMultisigISMValidatorsDecorator(),
		// Reject MsgModuleQuerySafe with more than MaxModuleQuerySafeRequests requests.
		NewModuleQuerySafeRequestsDecorator(),
		// Charge deterministic gas for MsgPayForFibre checks.
		fibreante.NewFibreSignatureGasDecorator(),
		// Ensure that the tx's gas limit is > the gas consumed based on the blob size(s).
		// Contract: must be called after all decorators that consume gas.
		// Note: does not consume gas from the gas meter.
		blobante.NewMinGasPFBDecorator(),
		// Ensure that the blob shares occupied by the tx <= the max shares
		// available to blob data in a data square.
		blobante.NewBlobShareDecorator(blobKeeper),
		// Reject unsettleable MsgPayForFibre txs in CheckTx and recheck to keep
		// replayed or stale promises out of the mempool.
		fibreante.NewFibreStatefulValidationDecorator(fibreKeeper),
		// Verify uncached MsgPayForFibre validator signatures.
		fibreante.NewFibreSigVerificationDecorator(fibreKeeper, sigCache),
		// Ensure that txs with MsgSubmitProposal/MsgExec have at least one message and param filters are applied.
		NewParamFilterDecorator(paramFilters),
		// Side effect: increment the nonce for all tx signers.
		ante.NewIncrementSequenceDecorator(accountKeeper),
		// Ensure that the tx is not an IBC packet or update message that has already been processed.
		ibcante.NewRedundantRelayDecorator(channelKeeper),
	)
}

var DefaultSigVerificationGasConsumer = ante.DefaultSigVerificationGasConsumer
