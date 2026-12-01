package grpc

import (
	"context"
	"net"
	"time"
)

// writeStallTimeout bounds one socket write on client and server connections.
// A var so tests can shorten it.
var writeStallTimeout = 10 * time.Second

// stallConn closes the connection when a write does not complete within
// [writeStallTimeout], so a peer that stops reading cannot pin queued data.
type stallConn struct {
	net.Conn
}

func (c *stallConn) Write(p []byte) (int, error) {
	if err := c.SetWriteDeadline(time.Now().Add(writeStallTimeout)); err != nil {
		return 0, err
	}
	n, err := c.Conn.Write(p)
	if err != nil {
		// Closing, not just failing the write, makes gRPC tear the transport down.
		_ = c.Close()
	}
	return n, err
}

// stallListener wraps every accepted connection in a [stallConn].
type stallListener struct {
	net.Listener
}

func (l stallListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &stallConn{Conn: c}, nil
}

// dialStallConn dials addr over TCP and wraps the connection in a [stallConn].
func dialStallConn(ctx context.Context, addr string) (net.Conn, error) {
	var d net.Dialer
	raw, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	return &stallConn{Conn: raw}, nil
}
