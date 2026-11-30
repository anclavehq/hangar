package cmdutil

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/api/http/response"
	"github.com/anclavehq/hangar/internal/client"
)

func TestFailMapsErrorsToExitCodesAndHints(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		tokenSource string
		wantExit    int
		wantCode    string
		wantHint    string
	}{
		{name: "usage", err: &UsageError{Message: "missing <bucket>", Usage: "hangar bucket get <bucket>", Command: "hangar bucket get"}, wantExit: ExitUsage, wantCode: "usage", wantHint: "usage: hangar bucket get <bucket>"},
		{name: "aborted", err: ErrAborted, wantExit: ExitError, wantCode: "aborted"},
		{name: "connection refused", err: fmt.Errorf("list buckets: %w", &client.ConnectionError{Server: "http://127.0.0.1:8080", Refused: true}), wantExit: ExitUnavailable, wantCode: "connection_failed", wantHint: "is the server running?"},
		{name: "unauthorized without token", err: &client.APIError{Status: 401, Message: "Missing or invalid Authorization header"}, wantExit: ExitAuth, wantCode: "unauthorized", wantHint: "no admin token found"},
		{name: "unauthorized with token", err: &client.APIError{Status: 401, Message: "Unauthorized"}, tokenSource: "HANGAR_ADMIN_TOKEN", wantExit: ExitAuth, wantCode: "unauthorized", wantHint: "rejected the admin token from HANGAR_ADMIN_TOKEN"},
		{name: "forbidden by public access block", err: &client.APIError{Status: 403, Code: response.CodePublicAccessBlocked, Message: "refused by the bucket settings"}, wantExit: ExitAuth, wantCode: "forbidden", wantHint: "public-access-block get"},
		{name: "bucket not found", err: fmt.Errorf("get bucket ghost: %w", &client.APIError{Status: 404, Code: response.CodeBucketNotFound, Message: "no bucket named ghost"}), wantExit: ExitNotFound, wantCode: "not_found", wantHint: "hangar bucket list"},
		{name: "access key not found", err: &client.APIError{Status: 404, Code: response.CodeAccessKeyNotFound, Message: "unknown access key"}, wantExit: ExitNotFound, wantCode: "not_found", wantHint: "hangar access-key list"},
		{name: "bucket not empty", err: &client.APIError{Status: 409, Code: response.CodeBucketNotEmpty, Message: "b still holds objects"}, wantExit: ExitConflict, wantCode: "conflict", wantHint: "--force"},
		{name: "rate limited", err: &client.APIError{Status: 429, Message: "Too many failed authentication attempts", RetryAfter: "30"}, wantExit: ExitUnavailable, wantCode: "rate_limited", wantHint: "retry after 30 seconds"},
		{name: "kms unavailable", err: &client.APIError{Status: 503, Code: response.CodeKMSUnavailable, Message: "key service down"}, wantExit: ExitUnavailable, wantCode: "unavailable", wantHint: "[kms]"},
		{name: "forbidden without a code has no hint", err: &client.APIError{Status: 403, Message: "public access block forbids making the bucket public"}, wantExit: ExitAuth, wantCode: "forbidden"},
		{name: "a not found message without a code has no hint", err: &client.APIError{Status: 404, Message: "bucket not found: ghost"}, wantExit: ExitNotFound, wantCode: "not_found"},
		{name: "unset setting", err: &client.APIError{Status: 404, Code: response.CodeNoSuchBucketPolicy, Message: "no policy"}, wantExit: ExitNotFound, wantCode: "not_found", wantHint: "nothing is set yet"},
		{name: "lifecycle run in progress", err: &client.APIError{Status: 409, Code: response.CodeLifecycleRunInProgress, Message: "busy"}, wantExit: ExitConflict, wantCode: "conflict", wantHint: "hangar lifecycle run status"},
		{name: "admin api disabled", err: &client.APIError{Status: 503, Code: response.CodeAdminAPIDisabled, Message: "off"}, wantExit: ExitUnavailable, wantCode: "unavailable", wantHint: "api.admin_token"},
		{name: "bad request", err: &client.APIError{Status: 400, Message: "invalid bucket name: A"}, wantExit: ExitError, wantCode: "invalid_request"},
		{name: "plain error", err: errors.New("read policy.json: no such file"), wantExit: ExitError, wantCode: "error"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, output := range []string{FormatTable, FormatJSON} {
				rt, stdout, stderr := newTestRuntime(output)
				rt.tokenSource = tt.tokenSource

				if got := rt.Fail(tt.err); got != tt.wantExit {
					t.Errorf("%s: exit = %d, want %d", output, got, tt.wantExit)
				}
				if stdout.Len() != 0 {
					t.Errorf("%s: stdout = %q, want nothing", output, stdout)
				}
				if !strings.Contains(stderr.String(), tt.wantHint) {
					t.Errorf("%s: stderr = %q, want hint %q", output, stderr, tt.wantHint)
				}
				if tt.wantHint == "" && strings.Contains(stderr.String(), "hint") {
					t.Errorf("%s: stderr = %q, want no hint", output, stderr)
				}
				if output == FormatJSON {
					assertJSONFailure(t, stderr.Bytes(), tt.wantCode)
				}
			}
		})
	}
}

func assertJSONFailure(t *testing.T, raw []byte, wantCode string) {
	t.Helper()

	var doc struct {
		Error Failure `json:"error"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("stderr is not JSON: %v: %q", err, raw)
	}
	if doc.Error.Code != wantCode || doc.Error.Message == "" {
		t.Errorf("error = %+v, want code %q and a message", doc.Error, wantCode)
	}
}

func TestFailTextFormat(t *testing.T) {
	rt, _, stderr := newTestRuntime(FormatTable)

	rt.Fail(&client.APIError{Status: 404, Code: response.CodeBucketNotFound, Message: "bucket not found: ghost"})

	want := "error: bucket not found: ghost (HTTP 404)\nhint: run 'hangar bucket list' to see the buckets\n"
	if stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}
