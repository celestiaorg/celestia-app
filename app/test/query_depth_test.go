package app_test

import (
	"context"
	"net"
	"strings"
	"testing"

	"github.com/celestiaorg/celestia-app/v11/app"
	testutil "github.com/celestiaorg/celestia-app/v11/test/util"
	"github.com/celestiaorg/go-square/v4/share"
	squaretx "github.com/celestiaorg/go-square/v4/tx"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/cosmos/gogoproto/proto"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/encoding/protowire"
)

// nestedModeInfo returns a ModeInfo with levels multisig levels around one
// single signer. Each level adds two message levels: ModeInfo and Multi.
func nestedModeInfo(levels int) *txtypes.ModeInfo {
	m := &txtypes.ModeInfo{Sum: &txtypes.ModeInfo_Single_{Single: &txtypes.ModeInfo_Single{Mode: 1}}}
	for range levels {
		m = &txtypes.ModeInfo{Sum: &txtypes.ModeInfo_Multi_{Multi: &txtypes.ModeInfo_Multi{ModeInfos: []*txtypes.ModeInfo{m}}}}
	}
	return m
}

func txWithModeInfo(levels int) *txtypes.Tx {
	return &txtypes.Tx{
		Body:     &txtypes.TxBody{Memo: "memo"},
		AuthInfo: &txtypes.AuthInfo{Fee: &txtypes.Fee{}, SignerInfos: []*txtypes.SignerInfo{{ModeInfo: nestedModeInfo(levels)}}},
	}
}

func txBytesWithModeInfo(t *testing.T, levels int) []byte {
	tx := txWithModeInfo(levels)
	body, err := proto.Marshal(tx.Body)
	require.NoError(t, err)
	authInfo, err := proto.Marshal(tx.AuthInfo)
	require.NoError(t, err)
	raw, err := proto.Marshal(&txtypes.TxRaw{BodyBytes: body, AuthInfoBytes: authInfo, Signatures: [][]byte{{}}})
	require.NoError(t, err)
	return raw
}

func blobTx(t *testing.T, inner []byte) []byte {
	blob, err := share.NewV0Blob(share.MustNewV0Namespace([]byte("ns")), []byte("data"))
	require.NoError(t, err)
	bz, err := squaretx.MarshalBlobTx(inner, blob)
	require.NoError(t, err)
	return bz
}

func indexWrapper(t *testing.T, inner []byte) []byte {
	bz, err := squaretx.MarshalIndexWrapper(inner, 1)
	require.NoError(t, err)
	return bz
}

// txWithNestedExec returns a tx whose message is levels MsgExec wrapped
// around a MsgSend. Each level adds an Any.
func txWithNestedExec(t *testing.T, levels int) *txtypes.Tx {
	var msg sdk.Msg = &banktypes.MsgSend{FromAddress: "a", ToAddress: "b"}
	for range levels {
		exec := authz.NewMsgExec(sdk.AccAddress("grantee"), []sdk.Msg{msg})
		msg = &exec
	}
	anyMsg, err := codectypes.NewAnyWithValue(msg)
	require.NoError(t, err)
	return &txtypes.Tx{Body: &txtypes.TxBody{Messages: []*codectypes.Any{anyMsg}}, AuthInfo: &txtypes.AuthInfo{Fee: &txtypes.Fee{}}}
}

type depthCase struct {
	name    string
	method  string
	req     proto.Message
	tooDeep bool
}

func depthCases(t *testing.T) []depthCase {
	return []depthCase{
		{"TxEncode honest", "TxEncode", &txtypes.TxEncodeRequest{Tx: txWithModeInfo(3)}, false},
		// Requests over 1 KiB use pooled buffers that gRPC frees after decoding.
		{"TxEncode large", "TxEncode", &txtypes.TxEncodeRequest{Tx: &txtypes.Tx{Body: &txtypes.TxBody{Memo: strings.Repeat("m", 64<<10)}, AuthInfo: &txtypes.AuthInfo{Fee: &txtypes.Fee{}}}}, false},
		{"TxEncode nested exec", "TxEncode", &txtypes.TxEncodeRequest{Tx: txWithNestedExec(t, 5)}, false},
		{"TxEncode deep mode info", "TxEncode", &txtypes.TxEncodeRequest{Tx: txWithModeInfo(60)}, true},
		{"Simulate deep mode info", "Simulate", &txtypes.SimulateRequest{Tx: txWithModeInfo(60)}, true},
		{"TxDecode honest", "TxDecode", &txtypes.TxDecodeRequest{TxBytes: txBytesWithModeInfo(t, 3)}, false},
		{"TxDecode deep mode info", "TxDecode", &txtypes.TxDecodeRequest{TxBytes: txBytesWithModeInfo(t, 60)}, true},
		{"TxDecode honest blob tx", "TxDecode", &txtypes.TxDecodeRequest{TxBytes: blobTx(t, txBytesWithModeInfo(t, 3))}, false},
		{"TxDecode deep mode info in blob tx", "TxDecode", &txtypes.TxDecodeRequest{TxBytes: blobTx(t, txBytesWithModeInfo(t, 60))}, true},
		{"TxDecode deep mode info in index wrapper", "TxDecode", &txtypes.TxDecodeRequest{TxBytes: indexWrapper(t, txBytesWithModeInfo(t, 60))}, true},
		{"Simulate deep mode info in tx bytes", "Simulate", &txtypes.SimulateRequest{TxBytes: txBytesWithModeInfo(t, 60)}, true},
		{"TxDecode deep mode info in wrapped blob tx", "TxDecode", &txtypes.TxDecodeRequest{TxBytes: blobTx(t, indexWrapper(t, txBytesWithModeInfo(t, 60)))}, true},
		{"TxEncode deep exec", "TxEncode", &txtypes.TxEncodeRequest{Tx: txWithNestedExec(t, 50)}, true},
	}
}

func newDepthTestApp(t *testing.T) *app.App {
	testApp, _ := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams())
	enc := testApp.GetEncodingConfig()
	testApp.RegisterTxService(client.Context{}.WithTxConfig(enc.TxConfig).WithInterfaceRegistry(enc.InterfaceRegistry))
	return testApp
}

// TestQueryRejectsDeeplyNestedRequests checks that ABCI queries with deeply
// nested request messages are rejected before they are decoded.
func TestQueryRejectsDeeplyNestedRequests(t *testing.T) {
	testApp := newDepthTestApp(t)
	for _, tc := range depthCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			data, err := proto.Marshal(tc.req)
			require.NoError(t, err)
			resp, err := testApp.Query(context.Background(), &abci.RequestQuery{Path: "/cosmos.tx.v1beta1.Service/" + tc.method, Data: data})
			require.NoError(t, err)
			if tc.tooDeep {
				require.NotZero(t, resp.Code)
				require.Contains(t, resp.Log, "nested too deeply")
				return
			}
			require.Zero(t, resp.Code, resp.Log)
		})
	}
}

// TestGRPCServerRejectsDeeplyNestedRequests checks the same over the gRPC
// server, which decodes requests without going through App.Query.
func TestGRPCServerRejectsDeeplyNestedRequests(t *testing.T) {
	testApp := newDepthTestApp(t)
	grpcCodec := codec.NewProtoCodec(testApp.GetEncodingConfig().InterfaceRegistry).GRPCCodec()
	srv := grpc.NewServer(grpc.ForceServerCodec(grpcCodec))
	testApp.RegisterGRPCServer(srv)
	lis := bufconn.Listen(1 << 20)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.ForceCodec(grpcCodec), grpc.MaxCallRecvMsgSize(64<<20)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	for _, tc := range depthCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			var resp codectypes.Any // any gogoproto message accepts the response bytes as unknown fields
			err := conn.Invoke(context.Background(), "/cosmos.tx.v1beta1.Service/"+tc.method, tc.req, &resp)
			if tc.tooDeep {
				require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
				require.ErrorContains(t, err, "nested too deeply")
				return
			}
			require.NoError(t, err)
		})
	}
}

// TestQueryRejectsStackOverflowingRequest sends a request deep enough to
// overflow the goroutine stack of the gogoproto decoders, which stops the
// process. It must be rejected before it is decoded.
func TestQueryRejectsStackOverflowingRequest(t *testing.T) {
	testApp := newDepthTestApp(t)
	// ModeInfo.multi and ModeInfo.Multi.mode_infos are both field 2.
	bz := nestRaw(nil, 2, 3_000_000)
	bz = nestRaw(bz, 2, 1) // SignerInfo.mode_info
	bz = nestRaw(bz, 1, 1) // AuthInfo.signer_infos
	bz = nestRaw(bz, 2, 1) // Tx.auth_info
	bz = nestRaw(bz, 1, 1) // SimulateRequest.tx
	resp, err := testApp.Query(context.Background(), &abci.RequestQuery{Path: "/cosmos.tx.v1beta1.Service/Simulate", Data: bz})
	require.NoError(t, err)
	require.Contains(t, resp.Log, "nested too deeply")
}

// nestRaw wraps inner in levels length-delimited fields with number num,
// from the inside out, so the cost is linear in levels.
func nestRaw(inner []byte, num protowire.Number, levels int) []byte {
	sizes := make([]int, levels+1)
	sizes[0] = len(inner)
	for i := 1; i <= levels; i++ {
		sizes[i] = protowire.SizeTag(num) + protowire.SizeBytes(sizes[i-1])
	}
	out := make([]byte, 0, sizes[levels])
	for i := levels; i >= 1; i-- {
		out = protowire.AppendTag(out, num, protowire.BytesType)
		out = protowire.AppendVarint(out, uint64(sizes[i-1]))
	}
	return append(out, inner...)
}

// TestSimulateQueryRejectsDeeplyNestedTx checks the /app/simulate query, whose
// data is an encoded tx.
func TestSimulateQueryRejectsDeeplyNestedTx(t *testing.T) {
	testApp := newDepthTestApp(t)
	for _, tx := range [][]byte{txBytesWithModeInfo(t, 60), indexWrapper(t, txBytesWithModeInfo(t, 60))} {
		res, err := testApp.Query(context.Background(), &abci.RequestQuery{Path: "/app/simulate", Data: tx})
		require.NoError(t, err)
		require.Contains(t, res.Log, "nested too deeply")
	}
}
