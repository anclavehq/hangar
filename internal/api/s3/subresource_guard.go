package s3

import "github.com/gofiber/fiber/v2"

// The authorization middlewares derive one action from the query string while the handlers pick
// theirs with a different precedence, so a request naming two subresources, or an empty value
// where the handlers test for a non-empty one, could be authorized for one action and run as
// another. No client sends such a request, so it is refused outright.
var (
	bucketSelectors = append([]string{"delete"}, knownBucketSubresources...)

	objectSelectors = []string{"acl", "attributes", "legal-hold", "restore", "retention", "tagging", "uploadId", "uploads"}

	valuedParameters = []string{"partNumber", "uploadId", "versionId"}
)

func subresourceGuardMiddleware(c *fiber.Ctx) error {
	selectors := bucketSelectors
	if objectKey(c) != "" {
		selectors = objectSelectors
	}

	args := c.Request().URI().QueryArgs()

	present := 0
	for _, name := range selectors {
		if args.Has(name) {
			present++
		}
	}
	if present > 1 {
		return writeError(c, fiber.StatusBadRequest, "InvalidRequest", "a request may name only one subresource", c.Path())
	}

	for _, name := range valuedParameters {
		for _, value := range args.PeekMulti(name) {
			if len(value) == 0 {
				return writeError(c, fiber.StatusBadRequest, "InvalidArgument", name+" must not be empty", c.Path())
			}
		}
	}
	return c.Next()
}
