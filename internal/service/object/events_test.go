package object

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/database"
	bucketSvc "github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/events"
	"github.com/anclavehq/hangar/internal/testutil"
)

type fixedOrigin events.Origin

func (o fixedOrigin) ResolveOrigin() events.Origin {
	return events.Origin(o)
}

func setupEventBucket(t *testing.T, name string, emit bool) *events.Subscription {
	t.Helper()
	testutil.SetupServer(t)

	if _, err := bucketSvc.CreateBucket(&bucketSvc.CreateBucketRequest{Name: name}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if err := bucketSvc.SetEmitEventsForTest(name, emit); err != nil {
		t.Fatalf("SetEmitEventsForTest: %v", err)
	}

	o, err := events.Open(database.LocalStore())
	if err != nil {
		t.Fatalf("events.Open: %v", err)
	}
	sub, err := o.Subscribe("test")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	events.Install(o)
	t.Cleanup(func() { events.Install(nil) })
	return sub
}

func drainEvents(t *testing.T, sub *events.Subscription) []events.Record {
	t.Helper()

	var all []events.Record
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		records, err := sub.Next(ctx, 100)
		cancel()
		if errors.Is(err, context.DeadlineExceeded) {
			return all
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		all = append(all, records...)
		if err := sub.Ack(records[len(records)-1].Sequence); err != nil {
			t.Fatalf("Ack: %v", err)
		}
	}
}

func putSmall(t *testing.T, bucketName, key string) *PutObjectResponse {
	t.Helper()
	res, err := PutObject(&PutObjectRequest{Bucket: bucketName, Key: key, Body: bytes.NewReader([]byte("payload-" + key))})
	if err != nil {
		t.Fatalf("PutObject %s: %v", key, err)
	}
	return res
}

func TestObjectMutationsAppendEvents(t *testing.T) {
	origin := fixedOrigin{RequestID: "req-1", Principal: "AKID", SourceIP: "10.0.0.1"}

	tests := []struct {
		name       string
		versioning bool
		mutate     func(t *testing.T) error
		want       []events.Name
	}{
		{
			name: "put",
			mutate: func(t *testing.T) error {
				_, err := PutObject(&PutObjectRequest{Bucket: "evb", Key: "k", Body: bytes.NewReader([]byte("x")), Origin: origin})
				return err
			},
			want: []events.Name{events.ObjectCreatedPut},
		},
		{
			name: "post upload",
			mutate: func(t *testing.T) error {
				_, err := PutObject(&PutObjectRequest{Bucket: "evb", Key: "k", Body: bytes.NewReader([]byte("x")), Event: events.ObjectCreatedPost, Origin: origin})
				return err
			},
			want: []events.Name{events.ObjectCreatedPost},
		},
		{
			name: "copy",
			mutate: func(t *testing.T) error {
				putSmall(t, "evb", "src")
				_, err := CopyObject(&CopyObjectRequest{SrcBucket: "evb", SrcKey: "src", DstBucket: "evb", DstKey: "k", Origin: origin})
				return err
			},
			want: []events.Name{events.ObjectCreatedPut, events.ObjectCreatedCopy},
		},
		{
			name: "multipart complete",
			mutate: func(t *testing.T) error {
				init, err := InitiateMultipart(&InitiateMultipartRequest{Bucket: "evb", Key: "k"})
				if err != nil {
					return err
				}
				if _, err := UploadPart(&UploadPartRequest{Bucket: "evb", Key: "k", UploadID: init.UploadID, PartNumber: 1, Body: bytes.NewReader([]byte("part"))}); err != nil {
					return err
				}
				_, err = CompleteMultipart(&CompleteMultipartRequest{Bucket: "evb", Key: "k", UploadID: init.UploadID, Parts: []int{1}, Origin: origin})
				return err
			},
			want: []events.Name{events.ObjectCreatedCompleteMultipartUpload},
		},
		{
			name: "unversioned delete",
			mutate: func(t *testing.T) error {
				putSmall(t, "evb", "k")
				_, err := DeleteObject(&DeleteObjectRequest{Bucket: "evb", Key: "k", Origin: origin})
				return err
			},
			want: []events.Name{events.ObjectCreatedPut, events.ObjectRemovedDelete},
		},
		{
			name:       "versioned delete marker then version delete",
			versioning: true,
			mutate: func(t *testing.T) error {
				put := putSmall(t, "evb", "k")
				if _, err := DeleteObject(&DeleteObjectRequest{Bucket: "evb", Key: "k", Origin: origin}); err != nil {
					return err
				}
				_, err := DeleteObject(&DeleteObjectRequest{Bucket: "evb", Key: "k", VersionID: put.VersionID, Origin: origin})
				return err
			},
			want: []events.Name{events.ObjectCreatedPut, events.ObjectRemovedDeleteMarkerCreated, events.ObjectRemovedDelete},
		},
		{
			name: "lifecycle expiration",
			mutate: func(t *testing.T) error {
				putSmall(t, "evb", "k")
				_, err := DeleteObject(&DeleteObjectRequest{Bucket: "evb", Key: "k", Initiator: DeleteByLifecycle})
				return err
			},
			want: []events.Name{events.ObjectCreatedPut, events.LifecycleExpirationDelete},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sub := setupEventBucket(t, "evb", true)
			if tt.versioning {
				if _, err := bucketSvc.UpdateVersioning("evb", true); err != nil {
					t.Fatalf("UpdateVersioning: %v", err)
				}
			}

			if err := tt.mutate(t); err != nil {
				t.Fatalf("mutate: %v", err)
			}

			got := drainEvents(t, sub)
			if len(got) != len(tt.want) {
				t.Fatalf("got %d events %+v, want %v", len(got), got, tt.want)
			}
			for i, rec := range got {
				if rec.Name != tt.want[i] || rec.Bucket != "evb" {
					t.Errorf("event %d = %s on %s, want %s on evb", i, rec.Name, rec.Bucket, tt.want[i])
				}
			}

			last := got[len(got)-1]
			if last.Key != "k" {
				t.Errorf("last event key=%q want k", last.Key)
			}
			if last.Name.IsCreation() && (last.Size == 0 || last.ETag == "" || last.ETag[0] == '"') {
				t.Errorf("creation event missing size or unquoted etag: %+v", last)
			}
			if last.Name != events.LifecycleExpirationDelete && (last.RequestID != "req-1" || last.Principal != "AKID" || last.SourceIP != "10.0.0.1") {
				t.Errorf("origin not recorded: %+v", last)
			}
		})
	}
}

func TestUploadInFlightWhenEventsTurnOnEmitsEvent(t *testing.T) {
	sub := setupEventBucket(t, "evb", false)

	body, feed := io.Pipe()
	done := make(chan error, 1)
	go func() {
		_, err := PutObject(&PutObjectRequest{Bucket: "evb", Key: "slow", ContentType: "text/plain", Body: body})
		done <- err
	}()

	if _, err := feed.Write([]byte("first part ")); err != nil {
		t.Fatalf("write first part: %v", err)
	}
	if err := bucketSvc.SetEmitEventsForTest("evb", true); err != nil {
		t.Fatalf("SetEmitEventsForTest: %v", err)
	}
	if _, err := feed.Write([]byte("second part")); err != nil {
		t.Fatalf("write second part: %v", err)
	}
	if err := feed.Close(); err != nil {
		t.Fatalf("close body: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("PutObject: %v", err)
	}

	got := drainEvents(t, sub)
	if len(got) != 1 || got[0].Key != "slow" || got[0].Name != events.ObjectCreatedPut {
		t.Fatalf("events = %+v, want one put of slow", got)
	}
}

func TestVersionedEventsCarryVersionIDs(t *testing.T) {
	sub := setupEventBucket(t, "evb", true)
	if _, err := bucketSvc.UpdateVersioning("evb", true); err != nil {
		t.Fatalf("UpdateVersioning: %v", err)
	}

	put := putSmall(t, "evb", "k")
	marker, err := DeleteObject(&DeleteObjectRequest{Bucket: "evb", Key: "k"})
	if err != nil {
		t.Fatalf("DeleteObject: %v", err)
	}

	got := drainEvents(t, sub)
	if len(got) != 2 {
		t.Fatalf("got %d events, want 2", len(got))
	}
	if got[0].VersionID != put.VersionID || got[1].VersionID != marker.VersionID {
		t.Fatalf("version ids = %q, %q; want %q, %q", got[0].VersionID, got[1].VersionID, put.VersionID, marker.VersionID)
	}
}

func TestRejectedWritesAppendNoEvent(t *testing.T) {
	tests := []struct {
		name   string
		mutate func() error
		want   error
	}{
		{
			name: "put precondition failed",
			mutate: func() error {
				_, err := PutObject(&PutObjectRequest{Bucket: "evb", Key: "k", Body: bytes.NewReader([]byte("y")), Conditions: WriteConditions{IfNoneMatch: "*"}})
				return err
			},
			want: ErrPreconditionFailed,
		},
		{
			name: "delete precondition failed",
			mutate: func() error {
				_, err := DeleteObject(&DeleteObjectRequest{Bucket: "evb", Key: "k", IfMatch: "\"nope\""})
				return err
			},
			want: ErrPreconditionFailed,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sub := setupEventBucket(t, "evb", true)
			putSmall(t, "evb", "k")
			drainEvents(t, sub)

			if err := tt.mutate(); !errors.Is(err, tt.want) {
				t.Fatalf("err=%v want %v", err, tt.want)
			}
			if got := drainEvents(t, sub); len(got) != 0 {
				t.Fatalf("rejected write appended %d events", len(got))
			}
		})
	}
}

func TestBucketsWithoutConsumersAppendNothing(t *testing.T) {
	sub := setupEventBucket(t, "quiet", false)

	putSmall(t, "quiet", "k")
	if _, err := DeleteObject(&DeleteObjectRequest{Bucket: "quiet", Key: "k"}); err != nil {
		t.Fatalf("DeleteObject: %v", err)
	}

	if got := drainEvents(t, sub); len(got) != 0 {
		t.Fatalf("bucket without consumers appended %d events", len(got))
	}

	it, err := database.LocalStore().NewIteratorWithPrefix([]byte("evq:r:"))
	if err != nil {
		t.Fatalf("iterator: %v", err)
	}
	defer it.Close()
	if it.First() {
		t.Fatalf("outbox holds a record for a bucket without consumers: %q", it.Key())
	}
}
