package notify

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/events"
)

func TestEventMessageShape(t *testing.T) {
	when := time.Date(2026, 11, 29, 10, 30, 0, 123e6, time.UTC)

	tests := []struct {
		name string
		rec  events.Record
		want map[string]any
	}{
		{
			name: "creation",
			rec: events.Record{
				Sequence: 42, Bucket: "photos", Key: "dir/red flower+1.jpg", VersionID: "v1", Name: events.ObjectCreatedPut,
				Size: 1024, ETag: "abc", TimeMilli: when.UnixMilli(), RequestID: "req", Principal: "AKID", SourceIP: "10.0.0.1",
			},
			want: map[string]any{
				"eventVersion": "2.1",
				"eventSource":  "aws:s3",
				"awsRegion":    "eu-west-3",
				"eventTime":    "2026-11-29T10:30:00.123Z",
				"eventName":    "ObjectCreated:Put",
				"userIdentity": map[string]any{"principalId": "AKID"},
				"requestParameters": map[string]any{
					"sourceIPAddress": "10.0.0.1",
				},
				"responseElements": map[string]any{"x-amz-request-id": "req", "x-amz-id-2": "req"},
				"s3": map[string]any{
					"s3SchemaVersion": "1.0",
					"configurationId": "rule-1",
					"bucket": map[string]any{
						"name":          "photos",
						"ownerIdentity": map[string]any{"principalId": ""},
						"arn":           "arn:aws:s3:::photos",
					},
					"object": map[string]any{
						"key":       "dir/red+flower%2B1.jpg",
						"size":      float64(1024),
						"eTag":      "abc",
						"versionId": "v1",
						"sequencer": "000000000000002A",
					},
				},
			},
		},
		{
			name: "removal without origin",
			rec:  events.Record{Sequence: 1, Bucket: "b", Key: "k", Name: events.LifecycleExpirationDelete, TimeMilli: when.UnixMilli()},
			want: map[string]any{
				"eventVersion": "2.1",
				"eventSource":  "aws:s3",
				"awsRegion":    "eu-west-3",
				"eventTime":    "2026-11-29T10:30:00.123Z",
				"eventName":    "LifecycleExpiration:Delete",
				"userIdentity": map[string]any{"principalId": ""},
				"s3": map[string]any{
					"s3SchemaVersion": "1.0",
					"configurationId": "rule-1",
					"bucket": map[string]any{
						"name":          "b",
						"ownerIdentity": map[string]any{"principalId": ""},
						"arn":           "arn:aws:s3:::b",
					},
					"object": map[string]any{"key": "k", "sequencer": "0000000000000001"},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := json.Marshal(newEventMessage(tt.rec, "rule-1", "eu-west-3"))
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}

			var got struct {
				Records []map[string]any `json:"Records"`
			}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			if len(got.Records) != 1 {
				t.Fatalf("Records=%d want 1", len(got.Records))
			}

			want, _ := json.Marshal(tt.want)
			have, _ := json.Marshal(got.Records[0])
			if string(want) != string(have) {
				t.Fatalf("record\n got %s\nwant %s", have, want)
			}
		})
	}
}
