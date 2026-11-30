package admin

import (
	"encoding/json"

	"github.com/gofiber/fiber/v2"
	"github.com/anclavehq/hangar/internal/api/http/response"
	"github.com/anclavehq/hangar/internal/service/object"
)

// rewrapResponse is the admin view of the rewrap job: object.RewrapStatus is also its stored state.
type rewrapResponse struct {
	State      string              `json:"state"`
	Bucket     string              `json:"bucket"`
	Cursor     object.RewrapCursor `json:"cursor"`
	Scanned    int64               `json:"scanned"`
	Rewrapped  int64               `json:"rewrapped"`
	Failed     int64               `json:"failed"`
	LastError  string              `json:"last_error"`
	StartedAt  int64               `json:"started_at"`
	FinishedAt int64               `json:"finished_at"`
}

func newRewrapResponse(status object.RewrapStatus) rewrapResponse {
	return rewrapResponse{
		State:      status.State,
		Bucket:     status.Bucket,
		Cursor:     status.Cursor,
		Scanned:    status.Scanned,
		Rewrapped:  status.Rewrapped,
		Failed:     status.Failed,
		LastError:  status.LastError,
		StartedAt:  status.StartedAt,
		FinishedAt: status.FinishedAt,
	}
}

type startRewrapRequest struct {
	Bucket string `json:"bucket"`
}

func StartKMSRewrap(c *fiber.Ctx) error {
	var req startRewrapRequest
	if body := c.Body(); len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			return response.InvalidBody(c, "Invalid JSON body")
		}
	}

	status, err := object.StartKMSRewrap(c.UserContext(), req.Bucket)
	recordAdmin(c, "kms.rewrap", "bucket", req.Bucket, err)

	if err != nil {
		return response.ServiceError(c, err)
	}

	c.Status(fiber.StatusAccepted)
	return response.JSON(c, newRewrapResponse(status))
}

func GetKMSRewrap(c *fiber.Ctx) error {
	status, err := object.KMSRewrapStatus()
	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, newRewrapResponse(status))
}
