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

var (
	errReplicaHeadersInvalid = errors.New("replica writes need a source version id and a source modification time in milliseconds")
	errReplicaOutOfScope     = errors.New("the key cannot write replicas to this bucket")
)

func canWriteReplicas(k *auth.S3Key) bool {
	return k.HasPermission(auth.PermAdmin) || k.HasPermission(auth.PermReplication)
}

func replicaSource(c *fiber.Ctx, bucketName string) (*object.ReplicaSource, error) {
	k, _ := c.Locals("s3_key").(*auth.S3Key)
	if !strings.EqualFold(c.Get(replication.HeaderReplica), "true") || k == nil || !canWriteReplicas(k) {
		return nil, nil
	}
	if !k.AllowsBucket(bucketName) {
		return nil, errReplicaOutOfScope
	}

	versionID := c.Get(replication.HeaderSourceVersionID)
	mtime, err := strconv.ParseInt(c.Get(replication.HeaderSourceMtime), 10, 64)
	if versionID == "" || err != nil || mtime <= 0 {
		return nil, errReplicaHeadersInvalid
	}

	return &object.ReplicaSource{VersionID: versionID, ModTime: mtime}, nil
}

func replicaErrorResponse(c *fiber.Ctx, err error, resource string) error {
	if errors.Is(err, errReplicaOutOfScope) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", err.Error(), resource)
	}
	return writeError(c, fiber.StatusBadRequest, "InvalidArgument", err.Error(), resource)
}
