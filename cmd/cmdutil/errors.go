package cmdutil

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/anclavehq/hangar/internal/api/http/response"
	"github.com/anclavehq/hangar/internal/client"
)

// Exit codes are part of the CLI contract: scripts and agents branch on them.
const (
	ExitOK          = 0
	ExitError       = 1
	ExitUsage       = 2
	ExitNotFound    = 3
	ExitConflict    = 4
	ExitAuth        = 5
	ExitUnavailable = 6
)

// ErrAborted is returned when the user answers no to a confirmation prompt.
var ErrAborted = errors.New("aborted")

// UsageError reports a wrong invocation; Usage is the command's usage line.
type UsageError struct {
	Message string
	Usage   string
	Command string
}

func (e *UsageError) Error() string {
	return e.Message
}

// Failure is an error classified for the terminal or for a JSON reader.
type Failure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	Exit    int    `json:"-"`
}

// Fail prints err on stderr, as text or as {"error": {...}}, and returns the exit code.
func (rt *Runtime) Fail(err error) int {
	failure := rt.Classify(err)

	if rt.JSON() {
		if writeErr := WriteJSON(rt.Err, map[string]Failure{"error": failure}); writeErr != nil {
			fmt.Fprintf(rt.Err, "error: %s\n", failure.Message)
		}
		return failure.Exit
	}

	fmt.Fprintf(rt.Err, "%s %s\n", rt.paint(colorRed, "error:"), failure.Message)

	var usageErr *UsageError
	if errors.As(err, &usageErr) && usageErr.Usage != "" {
		fmt.Fprintf(rt.Err, "usage: %s\n", usageErr.Usage)
		fmt.Fprintf(rt.Err, "run '%s --help' for details\n", usageErr.Command)
		return failure.Exit
	}

	if failure.Hint != "" {
		fmt.Fprintf(rt.Err, "%s %s\n", rt.paint(colorYellow, "hint:"), failure.Hint)
	}
	return failure.Exit
}

func (rt *Runtime) Classify(err error) Failure {
	var (
		usageErr *UsageError
		connErr  *client.ConnectionError
		apiErr   *client.APIError
	)

	switch {
	case errors.As(err, &usageErr):
		return Failure{Code: "usage", Message: err.Error(), Hint: usageHint(usageErr), Exit: ExitUsage}
	case errors.Is(err, ErrAborted):
		return Failure{Code: "aborted", Message: err.Error(), Exit: ExitError}
	case errors.As(err, &connErr):
		return Failure{Code: "connection_failed", Message: err.Error(), Hint: connectionHint(connErr), Exit: ExitUnavailable}
	case errors.As(err, &apiErr):
		return rt.classifyAPIError(err, apiErr)
	default:
		return Failure{Code: "error", Message: err.Error(), Exit: ExitError}
	}
}

func usageHint(e *UsageError) string {
	if e.Usage == "" {
		return ""
	}
	return "usage: " + e.Usage
}

func connectionHint(e *client.ConnectionError) string {
	switch {
	case e.Refused:
		return fmt.Sprintf("is the server running? The CLI targets %s: set --server or HANGAR_SERVER to change it", e.Server)
	case e.Timeout:
		return "the server did not answer in time: check it is healthy or raise --timeout"
	default:
		return fmt.Sprintf("check --server (%s) and, for an https server with a private CA, --ca-file", e.Server)
	}
}

func (rt *Runtime) classifyAPIError(err error, apiErr *client.APIError) Failure {
	failure := Failure{Message: err.Error(), Exit: ExitError, Code: "error"}

	switch apiErr.Status {
	case http.StatusBadRequest:
		failure.Code = "invalid_request"
	case http.StatusUnauthorized:
		failure.Code, failure.Exit, failure.Hint = "unauthorized", ExitAuth, rt.tokenHint()
	case http.StatusForbidden:
		failure.Code, failure.Exit, failure.Hint = "forbidden", ExitAuth, forbiddenHint(apiErr.Code)
	case http.StatusNotFound:
		failure.Code, failure.Exit, failure.Hint = "not_found", ExitNotFound, notFoundHint(apiErr.Code)
	case http.StatusConflict:
		failure.Code, failure.Exit, failure.Hint = "conflict", ExitConflict, conflictHint(apiErr.Code)
	case http.StatusTooManyRequests:
		failure.Code, failure.Exit, failure.Hint = "rate_limited", ExitUnavailable, retryHint(apiErr.RetryAfter)
	case http.StatusNotImplemented:
		failure.Code = "not_implemented"
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		failure.Code, failure.Exit, failure.Hint = "unavailable", ExitUnavailable, unavailableHint(apiErr.Code)
	}
	return failure
}

func (rt *Runtime) tokenHint() string {
	if rt.tokenSource == "" {
		return "no admin token found: pass --token, set HANGAR_ADMIN_TOKEN or HANGAR_ADMIN_TOKEN_FILE, " +
			"or run on the server host from its working directory to use data/secrets/admin-token"
	}
	return fmt.Sprintf("the server rejected the admin token from %s: check it matches the server's api.admin_token", rt.tokenSource)
}

func forbiddenHint(code response.Code) string {
	if code == response.CodePublicAccessBlocked {
		return "the bucket's public access block refuses this: see 'hangar bucket public-access-block get <bucket>'"
	}
	return ""
}

func notFoundHint(code response.Code) string {
	switch code {
	case response.CodeBucketNotFound:
		return "run 'hangar bucket list' to see the buckets"
	case response.CodeAccessKeyNotFound:
		return "run 'hangar access-key list' to see the access keys"
	case response.CodeKMSKeyNotFound:
		return "run 'hangar kms key list' to see the KMS keys"
	case response.CodeRemoteTargetNotFound:
		return "run 'hangar replication target list <bucket>' to see the targets"
	case response.CodeDriveNotFound:
		return "run 'hangar storage status' to see the drive paths"
	case response.CodeNoSuchBucketPolicy, response.CodeNoSuchPublicAccessBlock, response.CodeNoSuchCORSConfiguration,
		response.CodeNoSuchEncryption, response.CodeNoSuchLifecycle, response.CodeNoSuchLogging,
		response.CodeNoSuchObjectLock, response.CodeNoSuchReplication, response.CodeNoSuchTagSet,
		response.CodeNoSuchWebsiteConfiguration:
		return "nothing is set yet for this setting"
	default:
		return ""
	}
}

func conflictHint(code response.Code) string {
	switch code {
	case response.CodeBucketNotEmpty:
		return "add --force to delete the bucket with its objects"
	case response.CodeKMSKeyDisabled:
		return "enable it with 'hangar kms key enable <key-id>'"
	case response.CodeLifecycleRunInProgress:
		return "follow it with 'hangar lifecycle run status'"
	case response.CodeRewrapInProgress:
		return "follow it with 'hangar kms rewrap status'"
	case response.CodeDriveNotMissing:
		return "run 'hangar storage status': only a missing drive can be replaced"
	case response.CodeDriveNotMounted:
		return "mount the new disk on that path, then retry"
	default:
		return ""
	}
}

func retryHint(retryAfter string) string {
	if retryAfter == "" {
		return "retry later"
	}
	return fmt.Sprintf("retry after %s seconds", retryAfter)
}

func unavailableHint(code response.Code) string {
	switch code {
	case response.CodeKMSUnavailable:
		return "the KMS backend does not answer: check the [kms] settings of the server and 'hangar status'"
	case response.CodeAdminAPIDisabled:
		return "the server has no admin token configured: set api.admin_token or HANGAR_ADMIN_TOKEN on the server"
	default:
		return ""
	}
}
