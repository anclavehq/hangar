package lifecycle

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/events"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/storage"
)

func subscribeLifecycleEvents(t *testing.T, bucketName string) *events.Subscription {
	t.Helper()

	if err := bucket.SetEmitEventsForTest(bucketName, true); err != nil {
		t.Fatalf("SetEmitEventsForTest: %v", err)
	}

	o, err := events.Open(database.LocalStore())
	if err != nil {
		t.Fatalf("events.Open: %v", err)
	}
	sub, err := o.Subscribe("lifecycle-test")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	events.Install(o)
	t.Cleanup(func() { events.Install(nil) })
	return sub
}

func eventNamesAfter(t *testing.T, sub *events.Subscription) []events.Name {
	t.Helper()

	var names []events.Name
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		records, err := sub.Next(ctx, 100)
		cancel()
		if errors.Is(err, context.DeadlineExceeded) {
			return names
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		for _, rec := range records {
			names = append(names, rec.Name)
		}
		if err := sub.Ack(records[len(records)-1].Sequence); err != nil {
			t.Fatalf("Ack: %v", err)
		}
	}
}

func TestLifecycleRemovalsEmitLifecycleEvents(t *testing.T) {
	tests := []struct {
		name  string
		rule  bucket.LifecycleRule
		setup func(t *testing.T)
		want  events.Name
	}{
		{
			name: "expired current version becomes a lifecycle delete marker",
			rule: bucket.LifecycleRule{ID: "c", Enabled: true, ExpirationDays: 3},
			setup: func(t *testing.T) {
				putVersion(t, "lce", "doc")
				ageCurrent(t, "lce", "doc", 5)
			},
			want: events.LifecycleExpirationDeleteMarker,
		},
		{
			name: "expired noncurrent version is a lifecycle delete",
			rule: bucket.LifecycleRule{ID: "n", Enabled: true, NoncurrentDays: 1},
			setup: func(t *testing.T) {
				id := putVersion(t, "lce", "doc")
				putVersion(t, "lce", "doc")
				v, err := storage.GetObjectVersion("lce", "doc", id)
				if err != nil {
					t.Fatalf("get version: %v", err)
				}
				v.CreatedAt = daysAgo(10)
				if err := storage.StoreObjectVersion("lce", v); err != nil {
					t.Fatalf("store version: %v", err)
				}
				ageCurrent(t, "lce", "doc", 5)
			},
			want: events.LifecycleExpirationDelete,
		},
		{
			name: "expired lone delete marker is a lifecycle delete",
			rule: bucket.LifecycleRule{ID: "m", Enabled: true, ExpiredObjectDeleteMarker: true},
			setup: func(t *testing.T) {
				id := putVersion(t, "lce", "doc")
				if _, err := object.DeleteObject(&object.DeleteObjectRequest{Bucket: "lce", Key: "doc"}); err != nil {
					t.Fatalf("delete: %v", err)
				}
				if _, err := object.DeleteObject(&object.DeleteObjectRequest{Bucket: "lce", Key: "doc", VersionID: id}); err != nil {
					t.Fatalf("delete version: %v", err)
				}
			},
			want: events.LifecycleExpirationDelete,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupVersionedBucket(t, "lce")
			tt.setup(t)

			sub := subscribeLifecycleEvents(t, "lce")
			if err := bucket.PutLifecycle("lce", &bucket.LifecycleConfiguration{Rules: []bucket.LifecycleRule{tt.rule}}); err != nil {
				t.Fatalf("put cfg: %v", err)
			}
			if _, err := Run(context.Background()); err != nil {
				t.Fatalf("Run: %v", err)
			}

			names := eventNamesAfter(t, sub)
			if len(names) != 1 || names[0] != tt.want {
				t.Fatalf("events=%v want [%s]", names, tt.want)
			}
		})
	}
}
