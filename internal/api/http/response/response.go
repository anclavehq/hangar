package response

import (
	"errors"

	"github.com/gofiber/fiber/v2"
	"github.com/phuslu/log"
	"github.com/sowahq/hangar/internal/cluster"
	"github.com/sowahq/hangar/internal/service/auth"
	"github.com/sowahq/hangar/internal/service/bucket"
	"github.com/sowahq/hangar/internal/service/lifecycle"
	"github.com/sowahq/hangar/internal/service/object"
	"github.com/sowahq/hangar/internal/service/policy"
	"github.com/sowahq/hangar/internal/service/replication"
	"github.com/sowahq/hangar/internal/service/sse"
)

const InternalErrorMessage = "Internal server error"

type ErrorResponse struct {
	Error string `json:"error"`
}

var ErrResponseSent = errors.New("response already written")

type statusMapping struct {
	status  int
	targets []error
}

// serviceErrorStatuses is matched in order. The unavailable dependencies come first: they wrap
// the error of the dependency, such as a missing KMS key, which must not answer for them.
var serviceErrorStatuses = []statusMapping{
	{status: fiber.StatusServiceUnavailable, targets: []error{
		sse.ErrKeyringMasterMissing,
		sse.ErrKMSUnavailable,
		object.ErrRewrapNotStarted,
		lifecycle.ErrRunnerStopped,
		replication.ErrMasterKeyMissing,
		replication.ErrSecretKMS,
		replication.ErrServiceStopped,
	}},
	{status: fiber.StatusNotFound, targets: []error{
		bucket.ErrBucketNotFound,
		bucket.ErrCORSNotFound,
		bucket.ErrEncryptionNotFound,
		bucket.ErrLifecycleNotFound,
		bucket.ErrLoggingNotFound,
		bucket.ErrObjectLockNotConfigured,
		bucket.ErrNoBucketPolicy,
		bucket.ErrNoPublicAccessBlock,
		bucket.ErrReplicationNotFound,
		bucket.ErrRemoteTargetNotFound,
		bucket.ErrTaggingNotFound,
		bucket.ErrWebsiteNotFound,
		auth.ErrS3KeyNotFound,
		sse.ErrKMSKeyNotFound,
		object.ErrRewrapBucketNotFound,
		replication.ErrNoActiveStream,
		cluster.ErrLayoutNotFound,
		cluster.ErrNodeNotInLayout,
	}},
	{status: fiber.StatusConflict, targets: []error{
		bucket.ErrBucketExists,
		bucket.ErrBucketNotEmpty,
		bucket.ErrBucketHasPendingUploads,
		bucket.ErrBucketObjectLocked,
		bucket.ErrObjectLockNeedsVersion,
		bucket.ErrObjectLockCannotDisable,
		bucket.ErrVersioningLocked,
		bucket.ErrVersioningReplicated,
		bucket.ErrRemoteTargetExists,
		bucket.ErrRemoteTargetInUse,
		sse.ErrKMSKeyExists,
		sse.ErrKMSKeyDisabled,
		object.ErrRewrapRunning,
		lifecycle.ErrRunInProgress,
		lifecycle.ErrScheduledRunInProgress,
		cluster.ErrLayoutStale,
		cluster.ErrNoLayout,
	}},
	{status: fiber.StatusForbidden, targets: []error{
		bucket.ErrPublicBucketBlocked,
		bucket.ErrPublicPolicyBlocked,
	}},
	{status: fiber.StatusBadRequest, targets: []error{
		bucket.ErrInvalidBucketName,
		bucket.ErrInvalidArgument,
		bucket.ErrInvalidWebsite,
		bucket.ErrEncryptionAlgorithmInvalid,
		bucket.ErrObjectLockInvalidMode,
		bucket.ErrObjectLockInvalidRetain,
		bucket.ErrReplicationNeedsVersioning,
		auth.ErrPermissionRequired,
		auth.ErrInvalidPermission,
		policy.ErrMalformedPolicy,
		policy.ErrPolicyTooLarge,
		sse.ErrKMSKeyIDInvalid,
		sse.ErrKMSDescriptionTooLong,
		replication.ErrTargetInvalid,
		replication.ErrTargetNotVersioned,
		replication.ErrRulesInvalid,
		cluster.ErrLayoutInvalid,
	}},
	{status: fiber.StatusNotImplemented, targets: []error{
		sse.ErrKMSOperationUnsupported,
		object.ErrRewrapClusterMode,
	}},
	{status: fiber.StatusBadGateway, targets: []error{
		replication.ErrTargetUnreachable,
	}},
}

func Error(c *fiber.Ctx, code int, message string) error {
	_ = c.Status(code).JSON(ErrorResponse{Error: message})
	return ErrResponseSent
}

func InternalError(c *fiber.Ctx, err error) error {
	log.Error().Err(err).Str("method", c.Method()).Str("path", c.Path()).Msg("Admin request failed")
	return Error(c, fiber.StatusInternalServerError, InternalErrorMessage)
}

func ServiceError(c *fiber.Ctx, err error) error {
	var lifecycleErr *bucket.LifecycleConfigError
	if errors.As(err, &lifecycleErr) {
		return Error(c, fiber.StatusBadRequest, lifecycleErr.Error())
	}

	for _, mapping := range serviceErrorStatuses {
		for _, target := range mapping.targets {
			if !errors.Is(err, target) {
				continue
			}

			if mapping.status < fiber.StatusInternalServerError {
				return Error(c, mapping.status, err.Error())
			}

			log.Warn().Err(err).Str("method", c.Method()).Str("path", c.Path()).Msg("Admin request hit an unavailable dependency")
			return Error(c, mapping.status, target.Error())
		}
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
		return c.Status(fe.Code).JSON(ErrorResponse{Error: fe.Message})
	}

	_ = InternalError(c, err)

	return nil
}
