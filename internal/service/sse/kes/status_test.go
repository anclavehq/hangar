package kes

import (
	"errors"
	"net/http"
	"testing"

	"github.com/anclavehq/hangar/internal/service/sse"
)

func TestStatusErrorClassifiesRefusedCredentials(t *testing.T) {
	tests := []struct {
		name            string
		status          int
		wantPermission  bool
		wantUnavailable bool
	}{
		{name: "forbidden", status: http.StatusForbidden, wantPermission: true, wantUnavailable: true},
		{name: "unauthorized", status: http.StatusUnauthorized, wantPermission: true, wantUnavailable: true},
		{name: "server error", status: http.StatusInternalServerError, wantUnavailable: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := statusError(tt.status, []byte(`{"message":"not authorized: insufficient permissions"}`))
			if got := errors.Is(err, sse.ErrKMSPermissionDenied); got != tt.wantPermission {
				t.Fatalf("permission denied=%v want %v: %v", got, tt.wantPermission, err)
			}
			if got := errors.Is(err, sse.ErrKMSUnavailable); got != tt.wantUnavailable {
				t.Fatalf("unavailable=%v want %v: %v", got, tt.wantUnavailable, err)
			}
		})
	}
}
