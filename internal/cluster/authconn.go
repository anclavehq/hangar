package cluster

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"sync"
	"time"

	"github.com/anclavehq/hangar/internal/api/rpc"
)

const handshakeTimeout = 10 * time.Second

type authListener struct {
	net.Listener
	auth    *rpc.ConnAuth
	timeout time.Duration
}

func newAuthListener(ln net.Listener, auth *rpc.ConnAuth) *authListener {
	return &authListener{Listener: ln, auth: auth, timeout: handshakeTimeout}
}

func (l *authListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}

	// An error here would stop the server, and a connection that takes no deadline is already dead.
	_ = c.SetDeadline(time.Now().Add(l.timeout))

	return &authConn{Conn: c, auth: l.auth}, nil
}

type authConn struct {
	net.Conn
	auth *rpc.ConnAuth
	once sync.Once
}

func (c *authConn) peerCertificates() []*x509.Certificate {
	tc, ok := c.Conn.(*tls.Conn)
	if !ok {
		return nil
	}
	return tc.ConnectionState().PeerCertificates
}

func (c *authConn) Close() error {
	c.once.Do(func() {
		c.auth.Forget(c)
	})

	return c.Conn.Close()
}
