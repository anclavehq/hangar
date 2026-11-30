package notify

import (
	"errors"
	"testing"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/events"
)

func TestParseTargetARN(t *testing.T) {
	tests := []struct {
		name    string
		arn     string
		want    string
		wantErr bool
	}{
		{name: "canonical", arn: "arn:hangar:sqs::audit:webhook", want: "audit"},
		{name: "with region", arn: "arn:hangar:sqs:us-east-1:audit:webhook", want: "audit"},
		{name: "round trip", arn: TargetARN("a-1"), want: "a-1"},
		{name: "aws queue", arn: "arn:aws:sqs:us-east-1:123456789012:queue", wantErr: true},
		{name: "minio partition", arn: "arn:minio:sqs::audit:webhook", wantErr: true},
		{name: "other resource", arn: "arn:hangar:sqs::audit:kafka", wantErr: true},
		{name: "empty target", arn: "arn:hangar:sqs:::webhook", wantErr: true},
		{name: "garbage", arn: "audit", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseTargetARN(tt.arn)
			if tt.wantErr {
				if !errors.Is(err, ErrInvalidTargetARN) {
					t.Fatalf("err=%v want %v", err, ErrInvalidTargetARN)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("ParseTargetARN=%q, %v want %q", got, err, tt.want)
			}
		})
	}
}

func TestValidateEventPattern(t *testing.T) {
	tests := []struct {
		pattern string
		valid   bool
	}{
		{pattern: "s3:ObjectCreated:*", valid: true},
		{pattern: "s3:ObjectRemoved:*", valid: true},
		{pattern: "s3:LifecycleExpiration:*", valid: true},
		{pattern: "s3:ObjectCreated:Put", valid: true},
		{pattern: "s3:ObjectRemoved:DeleteMarkerCreated", valid: true},
		{pattern: "s3:ObjectRestore:*", valid: false},
		{pattern: "s3:ObjectCreated:Upload", valid: false},
		{pattern: "s3:*", valid: false},
		{pattern: "", valid: false},
	}

	for _, tt := range tests {
		t.Run(tt.pattern, func(t *testing.T) {
			err := ValidateEventPattern(tt.pattern)
			if tt.valid && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !tt.valid && !errors.Is(err, ErrUnsupportedEvent) {
				t.Fatalf("err=%v want %v", err, ErrUnsupportedEvent)
			}
		})
	}
}

func TestMatchingRules(t *testing.T) {
	cfg := bucket.NotificationConfiguration{Rules: []bucket.NotificationRule{
		{ID: "images", TargetID: "hook", Events: []string{"s3:ObjectCreated:*"}, Prefix: "img/", Suffix: ".jpg"},
		{ID: "deletes", TargetID: "hook", Events: []string{"s3:ObjectRemoved:Delete"}},
		{ID: "other-target", TargetID: "other", Events: []string{"s3:ObjectCreated:*"}},
	}}

	tests := []struct {
		name string
		rec  events.Record
		want []string
	}{
		{name: "prefix suffix and family match", rec: events.Record{Key: "img/a.jpg", Name: events.ObjectCreatedPut}, want: []string{"images"}},
		{name: "multipart counts as created", rec: events.Record{Key: "img/a.jpg", Name: events.ObjectCreatedCompleteMultipartUpload}, want: []string{"images"}},
		{name: "wrong suffix", rec: events.Record{Key: "img/a.png", Name: events.ObjectCreatedPut}},
		{name: "wrong prefix", rec: events.Record{Key: "doc/a.jpg", Name: events.ObjectCreatedPut}},
		{name: "exact removal name", rec: events.Record{Key: "x", Name: events.ObjectRemovedDelete}, want: []string{"deletes"}},
		{name: "other removal name", rec: events.Record{Key: "x", Name: events.ObjectRemovedDeleteMarkerCreated}},
		{name: "lifecycle is not a user delete", rec: events.Record{Key: "x", Name: events.LifecycleExpirationDelete}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := matchingRules(cfg, "hook", tt.rec)
			if len(got) != len(tt.want) {
				t.Fatalf("matched %+v want %v", got, tt.want)
			}
			for i, rule := range got {
				if rule.ID != tt.want[i] {
					t.Errorf("rule %d = %s want %s", i, rule.ID, tt.want[i])
				}
			}
		})
	}
}
