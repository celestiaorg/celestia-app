package app

import (
	"fmt"

	"cosmossdk.io/errors"
	apperr "github.com/celestiaorg/celestia-app/v13/app/errors"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/pkg/txutil"
	blobtypes "github.com/celestiaorg/celestia-app/v13/x/blob/types"
	fibretypes "github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	blobtx "github.com/celestiaorg/go-square/v4/tx"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
)

// CheckTx implements the ABCI interface and executes a tx in CheckTx mode. This
// method wraps the default Baseapp's method so that it can parse and check
// transactions that contain blobs.
func (app *App) CheckTx(req *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
	app.checkStateMu.Lock()
	defer app.checkStateMu.Unlock()

	if app.fastRecheck != nil && req.Type == abci.CheckTxType_Recheck {
		if res, ok := app.fastRecheck.recheck(req.Tx); ok {
			return res, nil
		}
	}

	tx := req.Tx

	// all txs must be less than or equal to the max tx size limit
	maxTxSize := appconsts.MaxTxSize
	if len(tx) > maxTxSize {
		return responseCheckTxWithEvents(errors.Wrapf(apperr.ErrTxExceedsMaxSize, "tx size %d bytes is larger than the application's configured MaxTxSize of %d bytes for version %d", len(tx), maxTxSize, appconsts.Version), 0, 0, []abci.Event{}, false), nil
	}

	// A recheck of a tx admitted with pure wrapper checks (recheckCacheable) skips them
	// and reuses the admitted decode; the mempool ignores signer/sequence on recheck.
	if req.Type == abci.CheckTxType_Recheck {
		if _, plain := txutil.PlainSDKBody(tx); plain {
			if sdkTx, ok := app.recheckTxs.get(tx); ok {
				return app.recheckDecoded(tx, sdkTx)
			}
		}
	}

	btx, isBlob, err := blobtx.UnmarshalBlobTxNoCopy(tx)
	if isBlob && err != nil {
		if errors.IsOf(err, blobtx.ErrNonCanonicalBlobTx, blobtx.ErrNestedBlobTx) {
			return responseCheckTxWithEvents(apperr.ErrNonCanonicalBlobTx, 0, 0, []abci.Event{}, false), nil
		}
		return responseCheckTxWithEvents(err, 0, 0, []abci.Event{}, false), err
	}

	// A blob tx is keyed by its inner tx, which is all BaseApp checks.
	if req.Type == abci.CheckTxType_Recheck && isBlob {
		if sdkTx, ok := app.recheckTxs.get(btx.Tx); ok {
			return app.recheckDecoded(btx.Tx, sdkTx)
		}
	}

	if isBlob {
		return app.handleBlobCheckTx(req, btx)
	}

	sdkTx, err := app.checkTxDecoder()(tx)
	if err != nil {
		return responseCheckTxWithEvents(err, 0, 0, []abci.Event{}, false), err
	}

	for _, msg := range sdkTx.GetMsgs() {
		if _, ok := msg.(*blobtypes.MsgPayForBlobs); ok {
			return responseCheckTxWithEvents(blobtypes.ErrNoBlobs, 0, 0, []abci.Event{}, false), nil
		}
	}

	msgCount := countExecutableMsgs(sdkTx.GetMsgs())
	if msgCount > appconsts.MaxSDKMessages {
		err := errors.Wrapf(apperr.ErrTxExceedsMaxSDKMessages, "tx contains %d messages, limit is %d", msgCount, appconsts.MaxSDKMessages)
		return responseCheckTxWithEvents(err, 0, 0, []abci.Event{}, false), nil
	}
	proofCount := countZKProofMsgs(sdkTx.GetMsgs())
	if proofCount > appconsts.MaxZKProofMessages {
		err := errors.Wrapf(apperr.ErrTxExceedsMaxZKProofMessages, "tx contains %d proof-work messages, limit is %d", proofCount, appconsts.MaxZKProofMessages)
		return responseCheckTxWithEvents(err, 0, 0, []abci.Event{}, false), nil
	}
	sigCount := countISMSignatures(sdkTx.GetMsgs())
	if sigCount > appconsts.MaxISMSignatures {
		err := errors.Wrapf(apperr.ErrTxExceedsMaxISMSignatures, "tx carries %d ISM signatures, limit is %d", sigCount, appconsts.MaxISMSignatures)
		return responseCheckTxWithEvents(err, 0, 0, []abci.Event{}, false), nil
	}

	// MsgPayForFibre must be the only message in its tx.
	if err := validatePayForFibreTxShape(sdkTx); err != nil {
		return responseCheckTxWithEvents(err, 0, 0, []abci.Event{}, false), nil
	}
	if err := validateTimeoutTxShape(sdkTx); err != nil {
		return responseCheckTxWithEvents(err, 0, 0, []abci.Event{}, false), nil
	}
	// A tx whose gas limit alone exceeds the block's SDK gas budget can never be
	// included. PayForFibre txs are bounded by their own per-block count instead.
	isPFF := fibretypes.PayForFibreMsg(sdkTx) != nil
	gasLimit := txGasLimit(sdkTx)
	if !isPFF && !fitsSDKGas(0, gasLimit) {
		err := errors.Wrapf(apperr.ErrTxExceedsMaxSDKGas, "tx gas limit is %d, limit is %d", gasLimit, appconsts.MaxSDKGas)
		return responseCheckTxWithEvents(err, 0, 0, []abci.Event{}, false), nil
	}

	res, err := app.forwardCheckTx(req, sdkTx)
	if err != nil || res.Code != abci.CodeTypeOK {
		return res, err
	}

	// Tell the mempool what this tx uses of the per-block limits, so that it
	// does not reap a tx that PrepareProposal would skip. PrepareProposal does
	// not count PayForFibre txs towards them, and blob txs never reach here.
	// The mempool keeps the usage from the first check and ignores recheck
	// responses, so a recheck reports none, whichever recheck path it takes.
	if !isPFF && req.Type == abci.CheckTxType_New {
		res.Usage = abci.TxUsage{
			SdkGas:          gasLimit,
			SdkMessages:     uint64(msgCount),
			ZkProofMessages: uint64(proofCount),
			IsmSignatures:   uint64(sigCount),
		}
	}
	// Like the usage, the execution group is only reported on the first
	// check.
	if isPFF && req.Type == abci.CheckTxType_New {
		res.ExecutionGroup = executionGroupPayForFibre
	}
	return res, nil
}

// The execution groups that CheckTx reports a tx in. A block runs its txs in
// ascending order of execution group: FilteredSquareBuilder.Fill puts the sdk
// txs first, then the blob txs, then the PayForFibre txs. The mempool uses the
// group to reap a signer's txs only in an order that a block can run them in.
const (
	// executionGroupSDK is the zero value, so CheckTx does not set it.
	executionGroupSDK uint32 = iota
	executionGroupBlob
	executionGroupPayForFibre
)

// recheckCacheable allows only messages whose wrapper checks are pure and whose
// decode stays near their raw size, so the cache's byte budget bounds its memory.
func recheckCacheable(tx sdk.Tx) bool {
	for _, msg := range tx.GetMsgs() {
		switch m := msg.(type) {
		case *fibretypes.MsgPayForFibre, *blobtypes.MsgPayForBlobs:
		case *banktypes.MsgSend:
			if !m.Amount.IsValid() {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// recheckDecoded rechecks raw on its cached decode, dropping the decode if raw fails.
func (app *App) recheckDecoded(raw []byte, sdkTx sdk.Tx) (*abci.ResponseCheckTx, error) {
	res, err := app.checkDecoded(&abci.RequestCheckTx{Tx: raw, Type: abci.CheckTxType_Recheck}, sdkTx)
	if err != nil || res.Code != abci.CodeTypeOK {
		app.recheckTxs.drop(raw)
	}
	return res, err
}

// checkDecoded runs BaseApp's CheckTx with sdkTx, the decode of req.Tx, and
// records the pass for fast recheck.
func (app *App) checkDecoded(req *abci.RequestCheckTx, sdkTx sdk.Tx) (res *abci.ResponseCheckTx, err error) {
	if f := app.fastRecheck; f != nil {
		if tr := f.begin(sdkTx); tr != nil {
			defer func() { f.end(req.Tx, sdkTx, tr, res, err) }()
		}
	}
	defer app.txHandoff.lend(req.Tx, sdkTx)()
	return app.BaseApp.CheckTx(req)
}

func (app *App) handleBlobCheckTx(req *abci.RequestCheckTx, btx *blobtx.BlobTx) (*abci.ResponseCheckTx, error) {
	baseReq := &abci.RequestCheckTx{Tx: btx.Tx, Type: req.GetType()}

	// Decode before ValidateBlobTx, which decodes without a recover.
	sdkTx, err := app.checkTxDecoder()(baseReq.Tx)
	if err != nil {
		return responseCheckTxWithEvents(err, 0, 0, []abci.Event{}, false), err
	}

	switch req.Type {
	case abci.CheckTxType_New:
		if err := blobtypes.ValidateBlobTx(app.encodingConfig.TxConfig, btx, appconsts.SubtreeRootThreshold, appconsts.Version); err != nil {
			return responseCheckTxWithEvents(err, 0, 0, []abci.Event{}, false), err
		}
	case abci.CheckTxType_Recheck:
		// no need to re-validate a blob
	default:
		err := fmt.Errorf("unknown RequestCheckTx type: %s", req.Type)
		return responseCheckTxWithEvents(err, 0, 0, []abci.Event{}, false), err
	}

	res, err := app.forwardCheckTx(baseReq, sdkTx)
	if err != nil || res.Code != abci.CodeTypeOK {
		return res, err
	}

	// Cache only txs that passed full CheckTx, so ProcessProposal skips
	// re-validation and invalid spam cannot evict legitimate entries.
	if req.Type == abci.CheckTxType_New {
		app.txCache.Set(btx.Tx, btx.Blobs)
		// The mempool keeps the execution group from the first check and
		// ignores recheck responses, so a recheck reports none.
		res.ExecutionGroup = executionGroupBlob
	}

	return res, nil
}

func (app *App) forwardCheckTx(req *abci.RequestCheckTx, sdkTx sdk.Tx) (*abci.ResponseCheckTx, error) {
	res, err := app.checkDecoded(req, sdkTx)
	if err != nil {
		return res, err
	}

	// BaseApp.CheckTx reports a failed tx via the response code with a nil
	// error. A failed tx may be malformed in ways that make signerDataFromTx
	// panic (e.g. a SignerInfo with an unset ModeInfo oneof), so skip it and
	// return the failure as-is.
	if res.Code != abci.CodeTypeOK {
		return res, nil
	}

	signerAddr, signerSeq, cosigners, err := signerDataFromTx(sdkTx)
	if err != nil {
		return responseCheckTxWithEvents(err, 0, 0, []abci.Event{}, false), err
	}

	res.Address = signerAddr
	res.Sequence = signerSeq
	res.Cosigners = cosigners
	// Also on a recheck miss: a full cache refuses admissions until the next sweep.
	if recheckCacheable(sdkTx) {
		app.recheckTxs.add(req.Tx, sdkTx)
	}
	return res, nil
}

func responseCheckTxWithEvents(err error, gw, gu uint64, events []abci.Event, debug bool) *abci.ResponseCheckTx {
	space, code, log := errors.ABCIInfo(err, debug)
	return &abci.ResponseCheckTx{
		Codespace: space,
		Code:      code,
		Log:       log,
		GasWanted: int64(gw),
		GasUsed:   int64(gu),
		Events:    events,
	}
}

// signerDataFromTx returns the address and the sequence of the tx's first
// signer, and the other signers of the tx as cosigners, each with the sequence
// it signed with. The mempool orders the txs of a signer by these sequences.
func signerDataFromTx(tx sdk.Tx) (addr []byte, seq uint64, cosigners []abci.TxSigner, err error) {
	sigTx, ok := tx.(authsigning.SigVerifiableTx)
	if !ok {
		return nil, 0, nil, fmt.Errorf("tx of type %T does not implement SigVerifiableTx", tx)
	}

	// GetSignaturesV2 panics on a malformed SignerInfo (e.g. an unset ModeInfo
	// oneof). Recover so a bad tx returns an error rather than crashing the
	// process, which is not always running under a recover (e.g. the mempool).
	defer func() {
		if r := recover(); r != nil {
			addr, seq, cosigners, err = nil, 0, nil, fmt.Errorf("failed to get signer data: %v", r)
		}
	}()

	sigs, err := sigTx.GetSignaturesV2()
	if err != nil {
		return nil, 0, nil, err
	}

	if len(sigs) == 0 {
		return nil, 0, nil, fmt.Errorf("tx of type %T contains no signatures", tx)
	}

	if sigs[0].PubKey == nil {
		return nil, 0, nil, fmt.Errorf("tx signer %d has no associated pubkey", 0)
	}

	cosigners, err = cosignersFromSignatures(sigTx, sigs)
	if err != nil {
		return nil, 0, nil, err
	}

	return sigs[0].PubKey.Address().Bytes(), sigs[0].Sequence, cosigners, nil
}

// cosignersFromSignatures returns every signer of the tx but the first, each
// with the sequence of its signature. A tx with one signer has none.
func cosignersFromSignatures(sigTx authsigning.SigVerifiableTx, sigs []signing.SignatureV2) ([]abci.TxSigner, error) {
	if len(sigs) < 2 {
		return nil, nil
	}

	// Take the addresses from the signers, so this never reads a pubkey that
	// may be nil. The ante handler checked that the tx has one signature per
	// signer, in the order of the signers.
	signers, err := sigTx.GetSigners()
	if err != nil {
		return nil, err
	}
	if len(signers) != len(sigs) {
		return nil, fmt.Errorf("tx has %d signers but %d signatures", len(signers), len(sigs))
	}

	cosigners := make([]abci.TxSigner, 0, len(sigs)-1)
	for i := 1; i < len(sigs); i++ {
		cosigners = append(cosigners, abci.TxSigner{
			Address:  signers[i],
			Sequence: sigs[i].Sequence,
		})
	}
	return cosigners, nil
}

// validatePayForFibreTxShape rejects txs that mix MsgPayForFibre with other
// messages, and txs whose payment promise fails stateless validation. Both
// CheckTx and ProcessProposal call this, so a promise that would fail
// ValidateBasic in FinalizeBlock never reaches the square.
func validatePayForFibreTxShape(tx sdk.Tx) error {
	msgs := tx.GetMsgs()
	for _, msg := range msgs {
		pff, isPFF := msg.(*fibretypes.MsgPayForFibre)
		if !isPFF {
			continue
		}
		if len(msgs) > 1 {
			return errors.Wrapf(apperr.ErrInvalidPayForFibreTx, "tx contains a MsgPayForFibre and %d total messages", len(msgs))
		}
		if err := pff.PaymentPromise.ValidateBasic(); err != nil {
			return errors.Wrapf(apperr.ErrInvalidPayForFibreTx, "invalid payment promise: %s", err)
		}
	}
	return nil
}

// validateTimeoutTxShape rejects a tx that holds a MsgPaymentPromiseTimeout and
// any other message. The proposal handlers run a timeout on its own to learn
// whether it changes its escrow, so nothing else in the tx may make it fail.
func validateTimeoutTxShape(tx sdk.Tx) error {
	msgs := tx.GetMsgs()
	if len(msgs) < 2 {
		return nil
	}
	for _, msg := range msgs {
		if _, ok := msg.(*fibretypes.MsgPaymentPromiseTimeout); ok {
			return errors.Wrapf(sdkerrors.ErrInvalidRequest, "tx contains a MsgPaymentPromiseTimeout and %d total messages", len(msgs))
		}
	}
	return nil
}

// checkTxDecoder returns the tx decoder with a recover, so a tx whose decoding
// panics is rejected like any other tx that fails to decode. The panic is
// logged at debug level because any peer can send such a tx.
func (app *App) checkTxDecoder() sdk.TxDecoder {
	return recoverTxDecoder(app.Logger().Debug, app.encodingConfig.TxConfig.TxDecoder())
}
