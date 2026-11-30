package replication_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/service/replication"
	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/internal/service/sse/vault"
	"github.com/anclavehq/hangar/internal/service/sse/vault/vaulttest"
)

func vaultKMS(srv **vaulttest.Server) func(t *testing.T) sse.Backend {
	return func(t *testing.T) sse.Backend {
		s := vaulttest.NewServer(t)
		s.AddKey("hangar-default", false)
		b, err := vault.New(vault.Config{Endpoint: s.URL, Mount: vaulttest.Mount, DefaultKey: "hangar-default", Auth: vault.StaticToken(vaulttest.RootToken), HTTPClient: s.Client()})
		if err != nil {
			t.Fatalf("vault backend: %v", err)
		}
		*srv = s
		return b
	}
}

func storedTarget(t *testing.T, h *harness) bucket.RemoteTarget {
	t.Helper()
	target, err := bucket.RemoteTargetByARN(srcBucket, h.target.ARN)
	if err != nil {
		t.Fatalf("load target: %v", err)
	}
	return target
}

func TestTargetSecretSealedThroughKMS(t *testing.T) {
	var vaultServer *vaulttest.Server
	tests := []struct {
		name    string
		install func(t *testing.T) sse.Backend
	}{
		{name: "built-in kms"},
		{name: "vault without a master key", install: vaultKMS(&vaultServer)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarnessWithKMS(t, tt.install)
			if tt.install != nil && len(config.MasterKey()) != 0 {
				t.Fatal("the vault case must run without a master key")
			}

			target := storedTarget(t, h)
			if target.SecretKeyID != sse.DefaultKMSKeyID || len(target.SealedSecretKey) == 0 {
				t.Fatalf("target sealed with key %q and %d sealed key bytes, want the default KMS key", target.SecretKeyID, len(target.SealedSecretKey))
			}
			if strings.Contains(string(target.SealedSecret), h.secret) {
				t.Fatal("the stored secret is in clear text")
			}

			h.restart()
			h.configure(bucket.ReplicationRule{ID: "all"})
			v := h.put("k", "body").VersionID
			h.waitStatus("k", v, object.ReplicationCompleted)
		})
	}
}

func TestLegacySecretStaysReadableAndMovesToTheKMS(t *testing.T) {
	h := newHarness(t)

	legacy, err := replication.SealLegacySecretForTest(srcBucket, storedTarget(t, h).ID, h.secret)
	if err != nil {
		t.Fatalf("seal legacy secret: %v", err)
	}
	err = bucket.UpdateRemoteTarget(srcBucket, storedTarget(t, h).ID, func(rt *bucket.RemoteTarget) bool {
		rt.SealedSecret, rt.SecretKeyID, rt.SealedSecretKey = legacy, "", nil
		return true
	})
	if err != nil {
		t.Fatalf("store legacy target: %v", err)
	}

	h.restart()
	h.configure(bucket.ReplicationRule{ID: "all"})
	v := h.put("k", "body").VersionID
	h.waitStatus("k", v, object.ReplicationCompleted)

	if target := storedTarget(t, h); target.SecretKeyID != sse.DefaultKMSKeyID || len(target.SealedSecretKey) == 0 {
		t.Fatalf("legacy target not moved to the KMS: key %q", target.SecretKeyID)
	}
}

func TestKMSOutageDelaysReplicationWithoutLoss(t *testing.T) {
	var vaultServer *vaulttest.Server
	h := newHarnessWithKMS(t, vaultKMS(&vaultServer))
	h.configure(bucket.ReplicationRule{ID: "all"})

	vaultServer.Down.Store(true)
	// Reinstalling drops the data keys cached when the target was added.
	sse.Install(sse.ActiveBackend())
	h.restart()
	v := h.put("k", "body").VersionID
	h.waitFor("a KMS error on the stream", func() bool { return strings.Contains(h.status().LastError, sse.ErrKMSUnavailable.Error()) })
	if got := sourceStatus(srcBucket, "k", v); got != object.ReplicationPending {
		t.Fatalf("status during the KMS outage = %q, want PENDING", got)
	}
	if st := h.status(); st.Backlog == 0 {
		t.Fatalf("status during the KMS outage = %+v, want the change kept in the backlog", st)
	}

	vaultServer.Down.Store(false)
	h.waitStatus("k", v, object.ReplicationCompleted)
}

func TestAddTargetWithUnreachableKMS(t *testing.T) {
	var vaultServer *vaulttest.Server
	h := newHarnessWithKMS(t, vaultKMS(&vaultServer))

	vaultServer.Down.Store(true)
	_, err := replication.AddTarget(context.Background(), srcBucket, replication.TargetInput{
		Endpoint:     "http://127.0.0.1:1",
		TargetBucket: dstBucket,
		AccessKeyID:  "AK",
		SecretKey:    h.secret,
	})
	if !errors.Is(err, replication.ErrSecretKMS) || !errors.Is(err, sse.ErrKMSUnavailable) {
		t.Fatalf("AddTarget err = %v, want a KMS error", err)
	}
}
