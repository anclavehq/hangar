package objectkey

import (
	"fmt"
	"net/url"
	"strings"
)

func FromPath(rawPath string) (string, error) {
	_, rawKey, found := strings.Cut(strings.TrimPrefix(rawPath, "/"), "/")
	if !found || rawKey == "" {
		return "", nil
	}

	key, err := url.PathUnescape(rawKey)
	if err != nil {
		return "", fmt.Errorf("decode object key %q: %w", rawKey, err)
	}

	return strings.Clone(key), nil
}
