package ioutils

import (
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"
)

func acceptPair(t *testing.T, timeouts ConnTimeouts) (server net.Conn, client net.Conn) {
	t.Helper()

	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ln := NewProgressListener(raw, timeouts)
	t.Cleanup(func() { _ = ln.Close() })

	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- conn
	}()

	client, err = net.Dial("tcp", raw.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	server, ok := <-accepted
	if !ok {
		t.Fatalf("accept failed")
	}
	t.Cleanup(func() { _ = server.Close() })

	return server, client
}

func trickle(client net.Conn, every time.Duration, count int) {
	for i := 0; i < count; i++ {
		time.Sleep(every)
		if _, err := client.Write([]byte("x")); err != nil {
			return
		}
	}
}

func readUntilError(conn net.Conn) (int, error) {
	buf := make([]byte, 64)
	total := 0
	for {
		n, err := conn.Read(buf)
		total += n
		if err != nil {
			return total, err
		}
	}
}

func TestProgressConnReadDeadlines(t *testing.T) {
	timeouts := ConnTimeouts{Progress: 150 * time.Millisecond, HeaderRead: 400 * time.Millisecond}

	tests := []struct {
		name          string
		releaseHeader bool
		idleDeadline  time.Duration
		trickleEvery  time.Duration
		trickleCount  int
		wantTimeout   bool
		minElapsed    time.Duration
		maxElapsed    time.Duration
	}{
		{name: "trickling header bytes hit the header timeout", trickleEvery: 50 * time.Millisecond, trickleCount: 40, wantTimeout: true, minElapsed: 350 * time.Millisecond, maxElapsed: 1500 * time.Millisecond},
		{name: "silent client after headers hits the progress timeout", releaseHeader: true, wantTimeout: true, minElapsed: 100 * time.Millisecond, maxElapsed: time.Second},
		{name: "progressing body outlives both timeouts", releaseHeader: true, trickleEvery: 50 * time.Millisecond, trickleCount: 16, wantTimeout: false, minElapsed: 700 * time.Millisecond, maxElapsed: 3 * time.Second},
		{name: "server idle deadline wins over the progress timeout", releaseHeader: true, idleDeadline: 500 * time.Millisecond, wantTimeout: true, minElapsed: 450 * time.Millisecond, maxElapsed: 1500 * time.Millisecond},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, client := acceptPair(t, timeouts)

			if tt.releaseHeader {
				ReleaseHeaderDeadline(server)
			}
			if tt.idleDeadline > 0 {
				if err := server.SetReadDeadline(time.Now().Add(tt.idleDeadline)); err != nil {
					t.Fatalf("set idle deadline: %v", err)
				}
			}

			go func() {
				trickle(client, tt.trickleEvery, tt.trickleCount)
				if !tt.wantTimeout {
					_ = client.Close()
				}
			}()

			start := time.Now()
			n, err := readUntilError(server)
			elapsed := time.Since(start)

			gotTimeout := errors.Is(err, os.ErrDeadlineExceeded)
			if gotTimeout != tt.wantTimeout {
				t.Fatalf("read err=%v after %d bytes, want timeout=%v", err, n, tt.wantTimeout)
			}
			if !tt.wantTimeout && (!errors.Is(err, io.EOF) || n != tt.trickleCount) {
				t.Fatalf("read %d bytes err=%v, want %d bytes then EOF", n, err, tt.trickleCount)
			}
			if elapsed < tt.minElapsed || elapsed > tt.maxElapsed {
				t.Fatalf("read ended after %v, want between %v and %v", elapsed, tt.minElapsed, tt.maxElapsed)
			}
		})
	}
}

func TestProgressConnClearingDeadlineRearmsHeaderTimeout(t *testing.T) {
	server, client := acceptPair(t, ConnTimeouts{Progress: time.Minute, HeaderRead: 200 * time.Millisecond})

	ReleaseHeaderDeadline(server)
	if err := server.SetReadDeadline(time.Time{}); err != nil {
		t.Fatalf("clear deadline: %v", err)
	}

	go trickle(client, 50*time.Millisecond, 40)

	start := time.Now()
	_, err := readUntilError(server)
	if !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(start) > 1500*time.Millisecond {
		t.Fatalf("read err=%v after %v, want header timeout of the next request", err, time.Since(start))
	}
}

func TestProgressConnStalledReaderWriteTimesOut(t *testing.T) {
	tests := []struct {
		name     string
		timeouts ConnTimeouts
		payload  int
	}{
		{name: "large write to a client that never reads", timeouts: ConnTimeouts{Progress: 200 * time.Millisecond}, payload: 64 << 20},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, _ := acceptPair(t, tt.timeouts)

			start := time.Now()
			n, err := server.Write(make([]byte, tt.payload))
			elapsed := time.Since(start)

			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("write err=%v after %d bytes, want deadline exceeded", err, n)
			}
			if elapsed > 3*time.Second {
				t.Fatalf("stalled write held for %v", elapsed)
			}
		})
	}
}
