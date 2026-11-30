package admin

import (
	"encoding/json"

	"github.com/gofiber/fiber/v2"
	"github.com/phuslu/log"
	"github.com/anclavehq/hangar/internal/api/http/response"
	bucketService "github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/replication"
	"github.com/anclavehq/hangar/internal/storage"
)

type bucketUsage struct {
	Bytes   int64 `json:"bytes"`
	Objects int64 `json:"objects"`
}

// bucketResponse is the admin view of a bucket. It is not BucketInfo itself because BucketInfo is
// the stored record, whose encoding leaves false flags out.
type bucketResponse struct {
	Name                 string                           `json:"name"`
	CreatedAt            int64                            `json:"created_at"`
	UpdatedAt            int64                            `json:"updated_at"`
	Public               bool                             `json:"public"`
	MaxBytes             int64                            `json:"max_bytes"`
	MaxObjects           int64                            `json:"max_objects"`
	VersioningEnabled    bool                             `json:"versioning_enabled"`
	VersioningConfigured bool                             `json:"versioning_configured"`
	ObjectLockEnabled    bool                             `json:"object_lock_enabled"`
	HasPolicy            bool                             `json:"has_policy"`
	PublicAccessBlock    *bucketService.PublicAccessBlock `json:"public_access_block,omitempty"`
	EmitEvents           bool                             `json:"emit_events"`
	HasReplication       bool                             `json:"has_replication"`
	Usage                *bucketUsage                     `json:"usage,omitempty"`
}

type listBucketsResponse struct {
	Buckets []bucketResponse `json:"buckets"`
	Count   int              `json:"count"`
}

func newBucketResponse(info *bucketService.BucketInfo) bucketResponse {
	return bucketResponse{
		Name:                 info.Name,
		CreatedAt:            info.CreatedAt,
		UpdatedAt:            info.UpdatedAt,
		Public:               info.Public,
		MaxBytes:             info.MaxBytes,
		MaxObjects:           info.MaxObjects,
		VersioningEnabled:    info.VersioningEnabled,
		VersioningConfigured: info.VersioningConfigured,
		ObjectLockEnabled:    info.ObjectLockEnabled,
		HasPolicy:            info.HasPolicy,
		PublicAccessBlock:    info.PublicAccessBlock,
		EmitEvents:           info.EmitEvents,
		HasReplication:       info.HasReplication,
	}
}

func ListBuckets(c *fiber.Ctx) error {
	buckets, err := bucketService.ListBuckets()
	if err != nil {
		return response.ServiceError(c, err)
	}

	out := listBucketsResponse{Buckets: make([]bucketResponse, 0, len(buckets.Buckets)), Count: buckets.Count}
	for i := range buckets.Buckets {
		out.Buckets = append(out.Buckets, newBucketResponse(&buckets.Buckets[i]))
	}

	return c.JSON(out)
}

func CreateBucket(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	req := &bucketService.CreateBucketRequest{
		Name: bucketName,
	}

	if body := c.Body(); len(body) > 0 {
		var opts publicRequest
		if err := json.Unmarshal(body, &opts); err != nil {
			return response.InvalidBody(c, "Invalid JSON body")
		}
		req.Public = opts.Public
	}

	created, err := bucketService.CreateBucket(req)

	recordAdmin(c, "bucket.create", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}

	return c.Status(fiber.StatusCreated).JSON(newBucketResponse(created.BucketInfo))
}

func GetBucket(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	bucketInfo, err := bucketService.GetBucket(bucketName)
	if err != nil {
		return response.ServiceError(c, err)
	}

	view := newBucketResponse(bucketInfo)
	if storage.MetadataStoreIsLocal() {
		bytes, objects, err := bucketService.GetUsage(bucketName)
		if err != nil {
			log.Warn().Err(err).Str("bucket", bucketName).Msg("Bucket usage unavailable; answering without it.")
		} else {
			view.Usage = &bucketUsage{Bytes: bytes, Objects: objects}
		}
	}

	return c.JSON(view)
}

func DeleteBucket(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	req := &bucketService.DeleteBucketRequest{
		Name:  bucketName,
		Force: c.QueryBool("force"),
	}

	err := bucketService.DeleteBucket(req)

	recordAdmin(c, "bucket.delete", "bucket", bucketName, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	if err := replication.BucketDeleted(bucketName); err != nil {
		return response.ServiceError(c, err)
	}

	return c.JSON(fiber.Map{
		"bucket": bucketName,
		"status": "deleted",
	})
}
