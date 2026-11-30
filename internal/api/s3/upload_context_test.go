package s3

import (
	"context"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/valyala/fasthttp"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/sse"
)

// requestContextKMS records whether a data key request received the fasthttp request context.
// The Vault and KES clients derive a deadline from the context they get, and a deadline derived
// from that context reads server state that a shutdown rewrites without synchronization.
type requestContextKMS struct {
	sse.LocalBackend
	sawRequestContext *atomic.Bool
}

func (b requestContextKMS) GenerateDataKey(ctx context.Context, keyID string, encryptionContext []byte) (sse.DataKey, error) {
	if _, ok := ctx.(*fasthttp.RequestCtx); ok {
		b.sawRequestContext.Store(true)
	}
	return b.LocalBackend.GenerateDataKey(ctx, keyID, encryptionContext)
}

func TestS3UploadsHandTheKMSAStandardContext(t *testing.T) {
	tests := []struct {
		name   string
		upload func(t *testing.T, s *s3TestServer) (int, string)
	}{
		{
			name: "put object",
			upload: func(t *testing.T, s *s3TestServer) (int, string) {
				resp, raw := s.doWithHeaders(t, http.MethodPut, "/sealed/obj", "", []byte("secret"), nil)
				return resp.StatusCode, string(raw)
			},
		},
		{
			name: "post policy",
			upload: func(t *testing.T, s *s3TestServer) (int, string) {
				body, ct := buildPostPolicyForm(t, s.key.AccessKeyID, s.key.SecretKey, "sealed", "obj", []byte("secret"))
				req, err := http.NewRequest(http.MethodPost, s.url+"/sealed", body)
				if err != nil {
					t.Fatalf("new request: %v", err)
				}
				req.Header.Set("Content-Type", ct)
				resp, err := s.client.Do(req)
				if err != nil {
					t.Fatalf("post: %v", err)
				}
				defer resp.Body.Close()
				raw, _ := io.ReadAll(resp.Body)
				return resp.StatusCode, string(raw)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newS3TestServer(t)
			enableMasterKey(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "sealed"}); err != nil {
				t.Fatalf("create bucket: %v", err)
			}
			if err := bucket.PutEncryption("sealed", &bucket.EncryptionConfig{Algorithm: "AES256"}); err != nil {
				t.Fatalf("put encryption: %v", err)
			}

			var saw atomic.Bool
			sse.Install(requestContextKMS{sawRequestContext: &saw})
			t.Cleanup(func() { sse.Install(nil) })

			if status, raw := tt.upload(t, s); status >= http.StatusMultipleChoices {
				t.Fatalf("upload status=%d body=%s", status, raw)
			}
			if saw.Load() {
				t.Fatal("the KMS received the fasthttp request context")
			}
		})
	}
}
