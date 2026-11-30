package kes_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"testing"

	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/internal/service/sse/kes"
	"github.com/anclavehq/hangar/internal/service/sse/kes/kestest"
)

func newBackend(t *testing.T, srv *kestest.Server, tlsConfig *tls.Config) *kes.Backend {
	t.Helper()
	b, err := kes.New(kes.Config{
		Endpoint:   srv.URL,
		DefaultKey: "hangar-default",
		HTTPClient: &http.Client{Transport: &http.Transport{TLSClientConfig: tlsConfig}},
	})
	if err != nil {
		t.Fatalf("new backend: %v", err)
	}
	return b
}

func TestKESDataKeys(t *testing.T) {
	ctx := context.Background()
	encCtx := []byte(`{"aws:s3:arn":"arn:aws:s3:::b/k"}`)

	tests := []struct {
		name    string
		run     func(t *testing.T, b *kes.Backend, srv *kestest.Server) error
		wantErr error
	}{
		{name: "round trip", run: func(t *testing.T, b *kes.Backend, _ *kestest.Server) error {
			return roundTrip(t, b, "app", encCtx, encCtx)
		}},
		{name: "context mismatch", wantErr: sse.ErrKMSDecryptFailed, run: func(t *testing.T, b *kes.Backend, _ *kestest.Server) error {
			return roundTrip(t, b, "app", encCtx, []byte(`{"aws:s3:arn":"arn:aws:s3:::b/other"}`))
		}},
		{name: "unknown key", wantErr: sse.ErrKMSKeyNotFound, run: func(t *testing.T, b *kes.Backend, _ *kestest.Server) error {
			_, err := b.GenerateDataKey(ctx, "missing", encCtx)
			return err
		}},
		{name: "default key created on first use", run: func(t *testing.T, b *kes.Backend, _ *kestest.Server) error {
			return roundTrip(t, b, "hangar-default", encCtx, encCtx)
		}},
		{name: "create list describe", run: func(t *testing.T, b *kes.Backend, _ *kestest.Server) error {
			k, err := b.CreateKey(ctx, "fresh", "")
			if err != nil {
				return err
			}
			if k.ID != "fresh" || k.CreatedAt == 0 {
				t.Fatalf("key=%+v", k)
			}
			if _, err := b.CreateKey(ctx, "fresh", ""); !errors.Is(err, sse.ErrKMSKeyExists) {
				t.Fatalf("duplicate create err=%v", err)
			}
			keys, err := b.ListKeys(ctx)
			if err == nil && len(keys) != 2 {
				t.Fatalf("keys=%+v", keys)
			}
			return err
		}},
		{name: "rotate unsupported", wantErr: sse.ErrKMSOperationUnsupported, run: func(t *testing.T, b *kes.Backend, _ *kestest.Server) error {
			_, err := b.RotateKey(ctx, "app")
			return err
		}},
		{name: "rewrap unsupported", wantErr: sse.ErrKMSOperationUnsupported, run: func(t *testing.T, b *kes.Backend, _ *kestest.Server) error {
			_, err := b.Rewrap(ctx, "app", nil, nil)
			return err
		}},
		{name: "kes down", wantErr: sse.ErrKMSUnavailable, run: func(t *testing.T, b *kes.Backend, srv *kestest.Server) error {
			srv.Down.Store(true)
			_, err := b.GenerateDataKey(ctx, "app", encCtx)
			return err
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := kestest.NewServer(t)
			srv.AddKey("app")
			b := newBackend(t, srv, srv.ClientTLS(t))

			if err := tt.run(t, b, srv); !errors.Is(err, tt.wantErr) {
				t.Fatalf("err=%v want %v", err, tt.wantErr)
			}
		})
	}
}

func roundTrip(t *testing.T, b *kes.Backend, keyID string, sealCtx, openCtx []byte) error {
	t.Helper()
	ctx := context.Background()

	dk, err := b.GenerateDataKey(ctx, keyID, sealCtx)
	if err != nil {
		return err
	}
	if len(dk.Plaintext) != 32 {
		t.Fatalf("data key len=%d", len(dk.Plaintext))
	}

	plain, err := b.Decrypt(ctx, keyID, dk.Sealed, openCtx)
	if err != nil {
		return err
	}
	if !bytes.Equal(plain, dk.Plaintext) {
		t.Fatal("decrypted data key differs")
	}
	return nil
}

func TestKESRequiresClientCertificate(t *testing.T) {
	srv := kestest.NewServer(t)
	srv.AddKey("app")

	withCert := srv.ClientTLS(t)
	withoutCert := &tls.Config{RootCAs: withCert.RootCAs, MinVersion: tls.VersionTLS12}

	b := newBackend(t, srv, withoutCert)
	if _, err := b.GenerateDataKey(context.Background(), "app", nil); !errors.Is(err, sse.ErrKMSUnavailable) {
		t.Fatalf("err=%v want ErrKMSUnavailable", err)
	}
}

func TestKESRejectsPlainHTTPEndpoint(t *testing.T) {
	if _, err := kes.New(kes.Config{Endpoint: "http://kes:7373", DefaultKey: "k", HTTPClient: http.DefaultClient}); err == nil {
		t.Fatal("plain http endpoint accepted")
	}
}
