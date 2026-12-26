package abci

import (
	"bytes"
	"context"
	"crypto/sha256"
	"math"
	"net"
	"testing"

	"cosmossdk.io/log"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/server"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// largeBlockServer is an embedded app that returns the txs it receives and
// uses their hash as the app hash.
type largeBlockServer struct {
	abci.UnimplementedABCIServer
}

func (largeBlockServer) PrepareProposal(_ context.Context, req *abci.RequestPrepareProposal) (*abci.ResponsePrepareProposal, error) {
	return &abci.ResponsePrepareProposal{Txs: req.Txs}, nil
}

func (largeBlockServer) FinalizeBlock(_ context.Context, req *abci.RequestFinalizeBlock) (*abci.ResponseFinalizeBlock, error) {
	return &abci.ResponseFinalizeBlock{AppHash: hashTxs(req.Txs)}, nil
}

func (largeBlockServer) ProcessProposal(context.Context, *abci.RequestProcessProposal) (*abci.ResponseProcessProposal, error) {
	return nil, status.Error(codes.Internal, "embedded app failed")
}

func hashTxs(txs [][]byte) []byte {
	sum := sha256.Sum256(bytes.Join(txs, nil))
	return sum[:]
}

// TestRemoteAppLargeBlock verifies that the connection the multiplexer opens to
// an embedded app carries blocks larger than the 4 MiB default message limit
// of gRPC unchanged, in both directions. A node that cannot pass such a block
// to an embedded app stops at that height.
func TestRemoteAppLargeBlock(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer(grpc.MaxRecvMsgSize(math.MaxInt32))
	abci.RegisterABCIServer(srv, &largeBlockServer{})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	svrCtx := server.NewDefaultContext()
	svrCtx.Viper.Set("proxy_app", "tcp://"+lis.Addr().String())
	svrCtx.Viper.Set("address", "tcp://"+lis.Addr().String())
	m := &Multiplexer{logger: log.NewNopLogger(), svrCtx: svrCtx}
	require.NoError(t, m.initRemoteGrpcConn())
	t.Cleanup(func() { _ = m.conn.Close() })
	client := NewRemoteABCIClientV2(m.conn)

	txs := make([][]byte, 5)
	for i := range txs {
		// 2 MiB per tx, with content that differs between and within the txs.
		txs[i] = make([]byte, 2<<20)
		for j := range txs[i] {
			txs[i][j] = byte((j + i) % 251)
		}
	}

	prepared, err := client.PrepareProposal(&abci.RequestPrepareProposal{Txs: txs})
	require.NoError(t, err)
	require.Len(t, prepared.Txs, len(txs))
	require.Equal(t, hashTxs(txs), hashTxs(prepared.Txs))

	finalized, err := client.FinalizeBlock(&abci.RequestFinalizeBlock{Txs: txs})
	require.NoError(t, err)
	require.Equal(t, hashTxs(txs), finalized.AppHash)

	// An error of the embedded app must not look like a rejected proposal.
	processed, err := client.ProcessProposal(&abci.RequestProcessProposal{Txs: txs})
	require.Nil(t, processed)
	require.Equal(t, codes.Internal, status.Code(err))
}
