package s3

import (
	"errors"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/service/replication"
)

var errReplicaHeadersInvalid = errors.New("replica writes need a source version id and a source modification time in milliseconds")

func canWriteReplicas(c *fiber.Ctx, bucketName string) bool {
	k, ok := c.Locals("s3_key").(*auth.S3Key)
	if !ok || k == nil {
		return false
	}
	return (k.HasPermission(auth.PermAdmin) || k.HasPermission(auth.PermReplication)) && k.AllowsBucket(bucketName)
}

func replicaSource(c *fiber.Ctx, bucketName string) (*object.ReplicaSource, error) {
	if !strings.EqualFold(c.Get(replication.HeaderReplica), "true") || !canWriteReplicas(c, bucketName) {
		return nil, nil
	}

	versionID := c.Get(replication.HeaderSourceVersionID)
	mtime, err := strconv.ParseInt(c.Get(replication.HeaderSourceMtime), 10, 64)
	if versionID == "" || err != nil || mtime <= 0 {
		return nil, errReplicaHeadersInvalid
	}

	return &object.ReplicaSource{VersionID: versionID, ModTime: mtime}, nil
}
