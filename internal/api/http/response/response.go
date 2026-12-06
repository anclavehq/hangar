package response

import (
	"errors"

	"github.com/anclavehq/hangar/internal/cluster"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/iam"
	"github.com/anclavehq/hangar/internal/service/lifecycle"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/service/policy"
	"github.com/anclavehq/hangar/internal/service/replication"
	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/storage/driveset"
	"github.com/gofiber/fiber/v2"
	"github.com/phuslu/log"
)

const InternalErrorMessage = "Internal server error"

// Code is the stable, machine-readable kind of an admin API error. Clients branch on it, never on
// the message, which may change.
type Code string

const (
	CodeInvalidArgument      Code = "InvalidArgument"
	CodeInvalidRequestBody   Code = "InvalidRequestBody"
	CodeInvalidBucketName    Code = "InvalidBucketName"
	CodeMalformedPolicy      Code = "MalformedPolicy"
	CodePolicyTooLarge       Code = "PolicyTooLarge"
	CodeVersioningRequired   Code = "VersioningRequired"
	CodeTargetNotVersioned   Code = "TargetNotVersioned"
	CodeUnauthorized         Code = "Unauthorized"
	CodeForbidden            Code = "Forbidden"
	CodePublicAccessBlocked  Code = "PublicAccessBlocked"
	CodeNotFound             Code = "NotFound"
	CodeBucketNotFound       Code = "BucketNotFound"
	CodeAccessKeyNotFound    Code = "AccessKeyNotFound"
	CodeKMSKeyNotFound       Code = "KMSKeyNotFound"
	CodeUserNotFound         Code = "UserNotFound"
	CodeGroupNotFound        Code = "GroupNotFound"
	CodePolicyNotFound       Code = "PolicyNotFound"
	CodeRoleNotFound         Code = "RoleNotFound"
	CodeSessionNotFound      Code = "SessionNotFound"
	CodeRemoteTargetNotFound Code = "RemoteTargetNotFound"
	CodeNoReplicationStream  Code = "NoReplicationStream"
	CodeLayoutNotFound       Code = "LayoutNotFound"
	CodeNodeNotInLayout      Code = "NodeNotInLayout"
	CodeDriveNotFound        Code = "DriveNotFound"

	CodeNoSuchBucketPolicy         Code = "NoSuchBucketPolicy"
	CodeNoSuchPublicAccessBlock    Code = "NoSuchPublicAccessBlock"
	CodeNoSuchCORSConfiguration    Code = "NoSuchCORSConfiguration"
	CodeNoSuchEncryption           Code = "NoSuchEncryptionConfiguration"
	CodeNoSuchLifecycle            Code = "NoSuchLifecycleConfiguration"
	CodeNoSuchLogging              Code = "NoSuchLoggingConfiguration"
	CodeNoSuchObjectLock           Code = "NoSuchObjectLockConfiguration"
	CodeNoSuchReplication          Code = "NoSuchReplicationConfiguration"
	CodeNoSuchTagSet               Code = "NoSuchTagSet"
	CodeNoSuchWebsiteConfiguration Code = "NoSuchWebsiteConfiguration"

	CodeMethodNotAllowed        Code = "MethodNotAllowed"
	CodeConflict                Code = "Conflict"
	CodeBucketExists            Code = "BucketExists"
	CodeBucketNotEmpty          Code = "BucketNotEmpty"
	CodeBucketHasPendingUploads Code = "BucketHasPendingUploads"
	CodeInvalidBucketState      Code = "InvalidBucketState"
	CodeRemoteTargetExists      Code = "RemoteTargetExists"
	CodeRemoteTargetInUse       Code = "RemoteTargetInUse"
	CodeKMSKeyExists            Code = "KMSKeyExists"
	CodeUserExists              Code = "UserExists"
	CodeGroupExists             Code = "GroupExists"
	CodePolicyExists            Code = "PolicyExists"
	CodeRoleExists              Code = "RoleExists"
	CodePolicyInUse             Code = "PolicyInUse"
	CodeKMSKeyDisabled          Code = "KMSKeyDisabled"
	CodeRewrapInProgress        Code = "RewrapInProgress"
	CodeLifecycleRunInProgress  Code = "LifecycleRunInProgress"
	CodeLayoutStale             Code = "LayoutStale"
	CodeNoDriveSet              Code = "NoDriveSet"
	CodeDriveNotMissing         Code = "DriveNotMissing"
	CodeDriveNotEmpty           Code = "DriveNotEmpty"
	CodeDriveNotMounted         Code = "DriveNotMounted"
	CodeNoLayout                Code = "NoLayout"
	CodeClusterBackupRunning    Code = "ClusterBackupRunning"
	CodeClusterNodesDown        Code = "ClusterNodesDown"
	CodeEntityTooLarge          Code = "EntityTooLarge"
	CodeTooManyRequests         Code = "TooManyRequests"

	CodeInternalError       Code = "InternalError"
	CodeNotImplemented      Code = "NotImplemented"
	CodeTargetUnreachable   Code = "TargetUnreachable"
	CodeServiceUnavailable  Code = "ServiceUnavailable"
	CodeServiceNotRunning   Code = "ServiceNotRunning"
	CodeMetadataUnavailable Code = "MetadataUnavailable"
	CodeKMSUnavailable      Code = "KMSUnavailable"
	CodeMasterKeyMissing    Code = "MasterKeyMissing"
	CodeAdminAPIDisabled    Code = "AdminAPIDisabled"
	CodeClusterModeDisabled Code = "ClusterModeDisabled"
	CodeAuditLogDisabled    Code = "AuditLogDisabled"
)

type ErrorResponse struct {
	Error string `json:"error"`
	Code  Code   `json:"code"`
}

var ErrResponseSent = errors.New("response already written")

type errorMapping struct {
	target error
	status int
	code   Code
}

// serviceErrors is matched in order. The unavailable dependencies come first: they wrap the error
// of the dependency, such as a missing KMS key, which must not answer for them.
var serviceErrors = []errorMapping{
	{sse.ErrKeyringMasterMissing, fiber.StatusServiceUnavailable, CodeMasterKeyMissing},
	{sse.ErrKMSUnavailable, fiber.StatusServiceUnavailable, CodeKMSUnavailable},
	{object.ErrRewrapNotStarted, fiber.StatusServiceUnavailable, CodeServiceNotRunning},
	{lifecycle.ErrRunnerStopped, fiber.StatusServiceUnavailable, CodeServiceNotRunning},
	{replication.ErrMasterKeyMissing, fiber.StatusServiceUnavailable, CodeMasterKeyMissing},
	{replication.ErrSecretKMS, fiber.StatusServiceUnavailable, CodeKMSUnavailable},
	{replication.ErrServiceStopped, fiber.StatusServiceUnavailable, CodeServiceNotRunning},
	{database.ErrNoMetadataCopy, fiber.StatusServiceUnavailable, CodeMetadataUnavailable},

	{bucket.ErrBucketNotFound, fiber.StatusNotFound, CodeBucketNotFound},
	{bucket.ErrCORSNotFound, fiber.StatusNotFound, CodeNoSuchCORSConfiguration},
	{bucket.ErrEncryptionNotFound, fiber.StatusNotFound, CodeNoSuchEncryption},
	{bucket.ErrLifecycleNotFound, fiber.StatusNotFound, CodeNoSuchLifecycle},
	{bucket.ErrLoggingNotFound, fiber.StatusNotFound, CodeNoSuchLogging},
	{bucket.ErrObjectLockNotConfigured, fiber.StatusNotFound, CodeNoSuchObjectLock},
	{bucket.ErrNoBucketPolicy, fiber.StatusNotFound, CodeNoSuchBucketPolicy},
	{bucket.ErrNoPublicAccessBlock, fiber.StatusNotFound, CodeNoSuchPublicAccessBlock},
	{bucket.ErrReplicationNotFound, fiber.StatusNotFound, CodeNoSuchReplication},
	{bucket.ErrRemoteTargetNotFound, fiber.StatusNotFound, CodeRemoteTargetNotFound},
	{bucket.ErrTaggingNotFound, fiber.StatusNotFound, CodeNoSuchTagSet},
	{bucket.ErrWebsiteNotFound, fiber.StatusNotFound, CodeNoSuchWebsiteConfiguration},
	{auth.ErrS3KeyNotFound, fiber.StatusNotFound, CodeAccessKeyNotFound},
	{iam.ErrUserNotFound, fiber.StatusNotFound, CodeUserNotFound},
	{iam.ErrGroupNotFound, fiber.StatusNotFound, CodeGroupNotFound},
	{iam.ErrPolicyNotFound, fiber.StatusNotFound, CodePolicyNotFound},
	{iam.ErrRoleNotFound, fiber.StatusNotFound, CodeRoleNotFound},
	{iam.ErrSessionNotFound, fiber.StatusNotFound, CodeSessionNotFound},
	{iam.ErrNotAttached, fiber.StatusNotFound, CodeNotFound},
	{iam.ErrNotMember, fiber.StatusNotFound, CodeNotFound},
	{sse.ErrKMSKeyNotFound, fiber.StatusNotFound, CodeKMSKeyNotFound},
	{object.ErrRewrapBucketNotFound, fiber.StatusNotFound, CodeBucketNotFound},
	{replication.ErrNoActiveStream, fiber.StatusNotFound, CodeNoReplicationStream},
	{cluster.ErrLayoutNotFound, fiber.StatusNotFound, CodeLayoutNotFound},
	{cluster.ErrNodeNotInLayout, fiber.StatusNotFound, CodeNodeNotInLayout},
	{driveset.ErrUnknownDrive, fiber.StatusNotFound, CodeDriveNotFound},

	{bucket.ErrBucketExists, fiber.StatusConflict, CodeBucketExists},
	{bucket.ErrBucketNotEmpty, fiber.StatusConflict, CodeBucketNotEmpty},
	{bucket.ErrBucketHasPendingUploads, fiber.StatusConflict, CodeBucketHasPendingUploads},
	{bucket.ErrBucketObjectLocked, fiber.StatusConflict, CodeInvalidBucketState},
	{bucket.ErrObjectLockNeedsVersion, fiber.StatusConflict, CodeVersioningRequired},
	{bucket.ErrObjectLockCannotDisable, fiber.StatusConflict, CodeInvalidBucketState},
	{bucket.ErrVersioningLocked, fiber.StatusConflict, CodeInvalidBucketState},
	{bucket.ErrVersioningReplicated, fiber.StatusConflict, CodeInvalidBucketState},
	{bucket.ErrRemoteTargetExists, fiber.StatusConflict, CodeRemoteTargetExists},
	{bucket.ErrRemoteTargetInUse, fiber.StatusConflict, CodeRemoteTargetInUse},
	{iam.ErrUserExists, fiber.StatusConflict, CodeUserExists},
	{iam.ErrGroupExists, fiber.StatusConflict, CodeGroupExists},
	{iam.ErrPolicyExists, fiber.StatusConflict, CodePolicyExists},
	{iam.ErrRoleExists, fiber.StatusConflict, CodeRoleExists},
	{iam.ErrPolicyInUse, fiber.StatusConflict, CodePolicyInUse},
	{sse.ErrKMSKeyExists, fiber.StatusConflict, CodeKMSKeyExists},
	{sse.ErrKMSKeyDisabled, fiber.StatusConflict, CodeKMSKeyDisabled},
	{object.ErrRewrapRunning, fiber.StatusConflict, CodeRewrapInProgress},
	{lifecycle.ErrRunInProgress, fiber.StatusConflict, CodeLifecycleRunInProgress},
	{lifecycle.ErrScheduledRunInProgress, fiber.StatusConflict, CodeLifecycleRunInProgress},
	{cluster.ErrLayoutStale, fiber.StatusConflict, CodeLayoutStale},
	{cluster.ErrNoLayout, fiber.StatusConflict, CodeNoLayout},
	{cluster.ErrBackupBusy, fiber.StatusConflict, CodeClusterBackupRunning},
	{cluster.ErrMembersAbsent, fiber.StatusConflict, CodeClusterNodesDown},
	{storage.ErrNoDriveSet, fiber.StatusConflict, CodeNoDriveSet},
	{driveset.ErrDriveNotMissing, fiber.StatusConflict, CodeDriveNotMissing},
	{driveset.ErrUnformatted, fiber.StatusConflict, CodeDriveNotEmpty},
	{driveset.ErrForeignDrive, fiber.StatusConflict, CodeDriveNotEmpty},
	{driveset.ErrNotMounted, fiber.StatusConflict, CodeDriveNotMounted},

	{bucket.ErrPublicBucketBlocked, fiber.StatusForbidden, CodePublicAccessBlocked},
	{bucket.ErrPublicPolicyBlocked, fiber.StatusForbidden, CodePublicAccessBlocked},

	{bucket.ErrInvalidBucketName, fiber.StatusBadRequest, CodeInvalidBucketName},
	{bucket.ErrInvalidArgument, fiber.StatusBadRequest, CodeInvalidArgument},
	{cluster.ErrBackupNoDir, fiber.StatusBadRequest, CodeInvalidArgument},
	{bucket.ErrInvalidWebsite, fiber.StatusBadRequest, CodeInvalidArgument},
	{bucket.ErrEncryptionAlgorithmInvalid, fiber.StatusBadRequest, CodeInvalidArgument},
	{bucket.ErrObjectLockInvalidMode, fiber.StatusBadRequest, CodeInvalidArgument},
	{bucket.ErrObjectLockInvalidRetain, fiber.StatusBadRequest, CodeInvalidArgument},
	{bucket.ErrReplicationNeedsVersioning, fiber.StatusBadRequest, CodeVersioningRequired},
	{auth.ErrPermissionRequired, fiber.StatusBadRequest, CodeInvalidArgument},
	{auth.ErrInvalidPermission, fiber.StatusBadRequest, CodeInvalidArgument},
	{auth.ErrUserKeyPermissions, fiber.StatusBadRequest, CodeInvalidArgument},
	{iam.ErrInvalidName, fiber.StatusBadRequest, CodeInvalidArgument},
	{iam.ErrInvalidTrust, fiber.StatusBadRequest, CodeInvalidArgument},
	{iam.ErrInvalidDuration, fiber.StatusBadRequest, CodeInvalidArgument},
	{policy.ErrMalformedPolicy, fiber.StatusBadRequest, CodeMalformedPolicy},
	{policy.ErrPolicyTooLarge, fiber.StatusBadRequest, CodePolicyTooLarge},
	{sse.ErrKMSKeyIDInvalid, fiber.StatusBadRequest, CodeInvalidArgument},
	{sse.ErrKMSDescriptionTooLong, fiber.StatusBadRequest, CodeInvalidArgument},
	{replication.ErrTargetInvalid, fiber.StatusBadRequest, CodeInvalidArgument},
	{replication.ErrTargetNotVersioned, fiber.StatusBadRequest, CodeTargetNotVersioned},
	{replication.ErrRulesInvalid, fiber.StatusBadRequest, CodeInvalidArgument},
	{cluster.ErrLayoutInvalid, fiber.StatusBadRequest, CodeInvalidArgument},

	{sse.ErrKMSOperationUnsupported, fiber.StatusNotImplemented, CodeNotImplemented},

	{replication.ErrTargetUnreachable, fiber.StatusBadGateway, CodeTargetUnreachable},
}

// statusCodes gives the code of an error that no sentinel describes, such as a router error.
var statusCodes = map[int]Code{
	fiber.StatusBadRequest:            CodeInvalidArgument,
	fiber.StatusUnauthorized:          CodeUnauthorized,
	fiber.StatusForbidden:             CodeForbidden,
	fiber.StatusNotFound:              CodeNotFound,
	fiber.StatusMethodNotAllowed:      CodeMethodNotAllowed,
	fiber.StatusConflict:              CodeConflict,
	fiber.StatusRequestEntityTooLarge: CodeEntityTooLarge,
	fiber.StatusTooManyRequests:       CodeTooManyRequests,
	fiber.StatusNotImplemented:        CodeNotImplemented,
	fiber.StatusServiceUnavailable:    CodeServiceUnavailable,
}

func codeForStatus(status int) Code {
	if code, ok := statusCodes[status]; ok {
		return code
	}
	if status < fiber.StatusInternalServerError {
		return CodeInvalidArgument
	}
	return CodeInternalError
}

func Error(c *fiber.Ctx, status int, code Code, message string) error {
	_ = c.Status(status).JSON(ErrorResponse{Error: message, Code: code})
	return ErrResponseSent
}

func InternalError(c *fiber.Ctx, err error) error {
	log.Error().Err(err).Str("method", c.Method()).Str("path", c.Path()).Msg("Admin request failed")
	return Error(c, fiber.StatusInternalServerError, CodeInternalError, InternalErrorMessage)
}

func InvalidBody(c *fiber.Ctx, message string) error {
	return Error(c, fiber.StatusBadRequest, CodeInvalidRequestBody, message)
}

func ServiceError(c *fiber.Ctx, err error) error {
	var lifecycleErr *bucket.LifecycleConfigError
	if errors.As(err, &lifecycleErr) {
		return Error(c, fiber.StatusBadRequest, CodeInvalidArgument, lifecycleErr.Error())
	}

	for _, mapping := range serviceErrors {
		if !errors.Is(err, mapping.target) {
			continue
		}

		if mapping.status < fiber.StatusInternalServerError {
			return Error(c, mapping.status, mapping.code, err.Error())
		}

		log.Warn().Err(err).Str("method", c.Method()).Str("path", c.Path()).Msg("Admin request hit an unavailable dependency")
		return Error(c, mapping.status, mapping.code, mapping.target.Error())
	}

	return InternalError(c, err)
}

func JSON(c *fiber.Ctx, data any) error {
	return c.JSON(data)
}

func ErrorHandler(c *fiber.Ctx, err error) error {
	if errors.Is(err, ErrResponseSent) {
		return nil
	}

	var fe *fiber.Error
	if errors.As(err, &fe) {
		return c.Status(fe.Code).JSON(ErrorResponse{Error: fe.Message, Code: codeForStatus(fe.Code)})
	}

	_ = InternalError(c, err)

	return nil
}
