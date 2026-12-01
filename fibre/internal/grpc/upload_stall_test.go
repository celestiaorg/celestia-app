package grpc

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v11/fibre/internal/tlsid"
	"github.com/celestiaorg/celestia-app/v11/fibre/validator"
	"github.com/celestiaorg/celestia-app/v11/x/fibre/types"
	core "github.com/cometbft/cometbft/types"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// staticHostRegistry resolves every validator to one address.
type staticHostRegistry string

func (r staticHostRegistry) GetHost(context.Context, *core.Validator) (validator.Host, error) {
	return validator.Host(r), nil
}

// stalledServer accepts one TLS HTTP/2 connection, grants it the largest
// flow-control windows, and stops reading once the first request starts,
// closing stalled. The connection stays open and keeps sending PRIORITY frames.
func stalledServer(t *testing.T, cert tls.Certificate) (lis net.Listener, stalled chan struct{}) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	stalled = make(chan struct{})
	done := make(chan struct{})
	t.Cleanup(func() {
		close(done)
		_ = lis.Close()
	})
	go func() {
		raw, err := lis.Accept()
		if err != nil {
			return
		}
		defer raw.Close()
		conn := tls.Server(raw, &tls.Config{
			Certificates: []tls.Certificate{cert},
			NextProtos:   []string{"h2"},
			MinVersion:   tls.VersionTLS13,
		})
		if stallAfterHeaders(conn) != nil {
			return
		}
		close(stalled)
		// Keep sending frames that need no reply, so the client sees a live
		// peer without queueing responses.
		fr := http2.NewFramer(conn, nil)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				if fr.WritePriority(1, http2.PriorityParam{Weight: 15}) != nil {
					return
				}
			}
		}
	}()
	return lis, stalled
}

func stallAfterHeaders(conn net.Conn) error {
	const maxWindow = 1<<31 - 1
	preface := make([]byte, len(http2Preface))
	if _, err := io.ReadFull(conn, preface); err != nil {
		return err
	}
	fr := http2.NewFramer(conn, conn)
	if err := fr.WriteSettings(http2.Setting{ID: http2.SettingInitialWindowSize, Val: maxWindow}); err != nil {
		return err
	}
	if err := fr.WriteWindowUpdate(0, maxWindow-65535); err != nil {
		return err
	}
	for {
		f, err := fr.ReadFrame()
		if err != nil {
			return err
		}
		switch f := f.(type) {
		case *http2.SettingsFrame:
			if !f.IsAck() {
				if err := fr.WriteSettingsAck(); err != nil {
					return err
				}
			}
		case *http2.HeadersFrame:
			return nil
		}
	}
}

// A validator that grants a large window and then stops reading blocks the
// client's writer, which keeps the queued rows reachable. The write deadline
// must close the connection so they are released, even though the peer keeps
// sending frames.
func TestUploadCodecReleasesRowsAfterConnectionStalls(t *testing.T) {
	// Registered first so it runs after the connections are gone.
	orig := writeStallTimeout
	t.Cleanup(func() { writeStallTimeout = orig })
	writeStallTimeout = 200 * time.Millisecond
	const chainID = "test-chain"
	signer := core.NewMockPV()
	cert, err := tlsid.BuildServerCert(signer, chainID)
	require.NoError(t, err)
	lis, stalled := stalledServer(t, cert)

	// More than the loopback socket buffers hold, so the writer blocks.
	const rowSize, rowCount = 1 << 20, 64
	pub, err := signer.GetPubKey()
	require.NoError(t, err)
	val := &core.Validator{Address: pub.Address(), PubKey: pub}
	newClient := DefaultNewClientFn(staticHostRegistry(lis.Addr().String()), func() string { return chainID }, 2*rowSize*rowCount, nil)
	client, err := newClient(t.Context(), val)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	var refs, taken atomic.Int32
	codec := NewUploadCodec(func() bool { refs.Add(1); taken.Add(1); return true }, func() { refs.Add(-1) })
	data := make([]byte, rowSize)
	rows := make([]*types.BlobRow, rowCount)
	for i := range rows {
		rows[i] = &types.BlobRow{Index: uint32(i), Data: data}
	}
	req := &types.UploadShardRequest{Shard: &types.BlobShard{Rows: rows}}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err = client.UploadShard(ctx, req, grpc.ForceCodecV2(codec))
	require.Equal(t, grpccodes.Unavailable, status.Code(err))
	<-stalled
	require.Positive(t, taken.Load())

	require.Eventually(t, func() bool {
		runtime.GC()
		return refs.Load() == 0
	}, 10*time.Second, 50*time.Millisecond, "row references still held")
}
