package replication_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/service/replication"
)

func TestAddTargetWarnsWhenTheTargetRefusesTheProbe(t *testing.T) {
	tests := []struct {
		name        string
		headStatus  int
		wantWarning bool
	}{
		{name: "head allowed", wantWarning: false},
		{name: "head refused", headStatus: http.StatusForbidden, wantWarning: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.proxy.headStatus.Store(int32(tt.headStatus))

			view, err := replication.AddTarget(context.Background(), srcBucket, replication.TargetInput{
				Endpoint:     h.target.Endpoint,
				TargetBucket: dstBucket,
				AccessKeyID:  h.target.AccessKeyID,
				SecretKey:    h.secret,
			})
			if err != nil {
				t.Fatalf("AddTarget: %v", err)
			}

			warned := len(view.Warnings) == 1 && strings.Contains(view.Warnings[0], "HEAD on target bucket "+dstBucket)
			if warned != tt.wantWarning || (!tt.wantWarning && len(view.Warnings) != 0) {
				t.Fatalf("warnings = %q, want a HEAD warning: %v", view.Warnings, tt.wantWarning)
			}
		})
	}
}
