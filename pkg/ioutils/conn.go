package ioutils

import (
	"crypto/tls"
	"fmt"
	"net"
	"sync/atomic"
	"time"
)

const (
	DefaultProgressTimeout   = 60 * time.Second
	DefaultHeaderReadTimeout = 30 * time.Second

	maxWriteSliceBytes = 64 << 10
)

type ConnTimeouts struct {
	Progress   time.Duration
	HeaderRead time.Duration
}

var DefaultConnTimeouts = ConnTimeouts{
	Progress:   DefaultProgressTimeout,
	HeaderRead: DefaultHeaderReadTimeout,
}

type ListenConfig struct {
	Network     string
	Addr        string
	Timeouts    ConnTimeouts
	TLSCertFile string
	TLSKeyFile  string
}

func Listen(cfg ListenConfig) (net.Listener, error) {
	ln, err := net.Listen(cfg.Network, cfg.Addr)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", cfg.Addr, err)
	}

	progress := NewProgressListener(ln, cfg.Timeouts)
	if cfg.TLSCertFile == "" && cfg.TLSKeyFile == "" {
		return progress, nil
	}

	cert, err := tls.LoadX509KeyPair(cfg.TLSCertFile, cfg.TLSKeyFile)
	if err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("load TLS key pair cert=%q key=%q: %w", cfg.TLSCertFile, cfg.TLSKeyFile, err)
	}

	return tls.NewListener(progress, &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{cert},
	}), nil
}

type progressListener struct {
	net.Listener
	timeouts ConnTimeouts
}

func NewProgressListener(ln net.Listener, timeouts ConnTimeouts) net.Listener {
	return &progressListener{Listener: ln, timeouts: timeouts}
}

func (l *progressListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}

	pc := &progressConn{Conn: conn, timeouts: l.timeouts}
	pc.armHeaderDeadline()
	return pc, nil
}

type progressConn struct {
	net.Conn
	timeouts       ConnTimeouts
	headerDeadline atomic.Int64
	idleDeadline   atomic.Int64
}

func (c *progressConn) armHeaderDeadline() {
	if c.timeouts.HeaderRead <= 0 {
		return
	}
	c.headerDeadline.Store(time.Now().Add(c.timeouts.HeaderRead).UnixNano())
}

func (c *progressConn) Read(p []byte) (int, error) {
	if c.idleDeadline.Load() == 0 {
		if err := c.Conn.SetReadDeadline(c.nextReadDeadline()); err != nil {
			return 0, err
		}
	}

	return c.Conn.Read(p)
}

func (c *progressConn) nextReadDeadline() time.Time {
	var deadline time.Time
	if c.timeouts.Progress > 0 {
		deadline = time.Now().Add(c.timeouts.Progress)
	}

	header := c.headerDeadline.Load()
	if header != 0 && (deadline.IsZero() || header < deadline.UnixNano()) {
		return time.Unix(0, header)
	}

	return deadline
}

func (c *progressConn) Write(p []byte) (int, error) {
	if c.timeouts.Progress <= 0 {
		return c.Conn.Write(p)
	}

	written := 0
	for written < len(p) {
		end := min(written+maxWriteSliceBytes, len(p))
		if err := c.Conn.SetWriteDeadline(time.Now().Add(c.timeouts.Progress)); err != nil {
			return written, err
		}

		n, err := c.Conn.Write(p[written:end])
		written += n
		if err != nil {
			return written, err
		}
	}

	return written, nil
}

func (c *progressConn) SetReadDeadline(t time.Time) error {
	if t.IsZero() {
		c.idleDeadline.Store(0)
		c.armHeaderDeadline()
	} else {
		c.idleDeadline.Store(t.UnixNano())
	}

	return c.Conn.SetReadDeadline(t)
}

func (c *progressConn) SetDeadline(t time.Time) error {
	if err := c.SetReadDeadline(t); err != nil {
		return err
	}

	return c.Conn.SetWriteDeadline(t)
}

func ReleaseHeaderDeadline(conn net.Conn) {
	if tc, ok := conn.(*tls.Conn); ok {
		conn = tc.NetConn()
	}

	if pc, ok := conn.(*progressConn); ok {
		pc.headerDeadline.Store(0)
	}
}
