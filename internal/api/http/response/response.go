package response

import (
	"errors"

	"github.com/gofiber/fiber/v2"
	"github.com/phuslu/log"
	"github.com/sowahq/hangar/internal/service/auth"
	"github.com/sowahq/hangar/internal/service/bucket"
)

const InternalErrorMessage = "Internal server error"

type ErrorResponse struct {
	Error string `json:"error"`
}

var ErrResponseSent = errors.New("response already written")

func Error(c *fiber.Ctx, code int, message string) error {
	_ = c.Status(code).JSON(ErrorResponse{Error: message})
	return ErrResponseSent
}

func ErrorWithLog(c *fiber.Ctx, code int, message string, err error, logMsg string) error {
	log.Error().Err(err).Msg(logMsg)
	return Error(c, code, message)
}

func InternalError(c *fiber.Ctx, err error) error {
	return ErrorWithLog(c, fiber.StatusInternalServerError, InternalErrorMessage, err, "Request failed: "+c.Method()+" "+c.Path())
}

var clientValidationErrors = []error{
	bucket.ErrInvalidBucketName,
	bucket.ErrBucketExists,
	bucket.ErrBucketNotFound,
	bucket.ErrBucketNotEmpty,
	bucket.ErrBucketHasPendingUploads,
	bucket.ErrBucketObjectLocked,
	bucket.ErrPublicBucketBlocked,
	auth.ErrBucketRequired,
	auth.ErrPermissionRequired,
	auth.ErrInvalidPermission,
}

func isClientValidationError(err error) bool {
	for _, target := range clientValidationErrors {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

func ServiceError(c *fiber.Ctx, err error, logMsg string) error {
	if isClientValidationError(err) {
		return ErrorWithLog(c, fiber.StatusBadRequest, err.Error(), err, logMsg)
	}
	return ErrorWithLog(c, fiber.StatusInternalServerError, InternalErrorMessage, err, logMsg)
}

func JSON(c *fiber.Ctx, data any) error {
	return c.JSON(data)
}

func Success(c *fiber.Ctx, data ...any) error {
	if len(data) > 0 {
		return c.JSON(data[0])
	}
	return c.JSON(fiber.Map{"status": "success"})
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
