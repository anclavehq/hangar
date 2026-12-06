package s3

import (
	"fmt"
	"sort"
	"strings"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/gofiber/fiber/v2"
	"github.com/phuslu/log"
)

const nullVersionID = "null"

type versionListQuery struct {
	prefix          string
	delimiter       string
	keyMarker       string
	versionIDMarker string
	maxKeys         int
}

type versionListEntry struct {
	key          string
	commonPrefix string
	version      *storage.Metadatas
	versionID    string
	isLatest     bool
}

type versionListPage struct {
	entries             []versionListEntry
	isTruncated         bool
	nextKeyMarker       string
	nextVersionIDMarker string
}

func handleListObjectVersions(c *fiber.Ctx) error {
	name := c.Params("bucket")

	if !hasPerm(c, auth.PermRead) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}

	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	q := versionListQuery{
		prefix:          c.Query("prefix"),
		delimiter:       c.Query("delimiter"),
		keyMarker:       c.Query("key-marker"),
		versionIDMarker: c.Query("version-id-marker"),
	}

	enc, encOK := listEncoding(c)
	if !encOK {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", "invalid encoding-type", "/"+name)
	}

	maxKeys, ok := parseMaxKeys(c)
	if !ok {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", "max-keys must be a non-negative integer", "/"+name)
	}
	q.maxKeys = maxKeys

	out := ListVersionsResult{
		Xmlns:           xmlNamespace,
		Name:            name,
		Prefix:          encodeListValue(enc, q.prefix),
		KeyMarker:       encodeListValue(enc, q.keyMarker),
		VersionIDMarker: q.versionIDMarker,
		MaxKeys:         maxKeys,
		Delimiter:       encodeListValue(enc, q.delimiter),
		EncodingType:    enc,
	}

	if maxKeys == 0 {
		return writeXML(c, fiber.StatusOK, out)
	}

	versions, _, err := storage.ScanBucketVersions(name)
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}

	heads, err := scanBucketHeads(name, q.prefix)
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}

	page := paginateVersions(heads, versions, q)
	owner := Owner{ID: currentKey(c), DisplayName: currentKey(c)}

	for _, e := range page.entries {
		switch {
		case e.commonPrefix != "":
			out.CommonPrefixes = append(out.CommonPrefixes, CommonPrefix{Prefix: encodeListValue(enc, e.commonPrefix)})
		case e.version.IsDeleteMarker:
			out.DeleteMarkers = append(out.DeleteMarkers, DeleteMarkerXML{
				Key:          encodeListValue(enc, e.key),
				VersionID:    e.versionID,
				IsLatest:     e.isLatest,
				LastModified: formatS3Time(e.version.CreatedAt),
				Owner:        owner,
			})
		default:
			out.Versions = append(out.Versions, ObjectVersionXML{
				Key:          encodeListValue(enc, e.key),
				VersionID:    e.versionID,
				IsLatest:     e.isLatest,
				LastModified: formatS3Time(e.version.CreatedAt),
				ETag:         e.version.ETag,
				Size:         e.version.Size,
				StorageClass: "STANDARD",
				Owner:        owner,
			})
		}
	}

	if page.isTruncated {
		out.IsTruncated = true
		out.NextKeyMarker = encodeListValue(enc, page.nextKeyMarker)
		out.NextVersionIDMarker = page.nextVersionIDMarker
	}

	return writeXML(c, fiber.StatusOK, out)
}

func scanBucketHeads(bucketName, prefix string) (map[string]*storage.Metadatas, error) {
	keyPrefix := "metadata:" + bucketName + "/"
	heads := map[string]*storage.Metadatas{}

	err := storage.ActiveMetadataStore().ListRaw(keyPrefix+prefix, "", func(k, v []byte) bool {
		m, err := storage.DecodeMetadata(v)
		if err != nil {
			log.Warn().Str("key", string(k)).Err(err).Msg("skipping undecodable object metadata in version listing")
			return true
		}
		heads[strings.TrimPrefix(string(k), keyPrefix)] = m
		return true
	})
	if err != nil {
		return nil, fmt.Errorf("scan bucket %s heads: %w", bucketName, err)
	}

	return heads, nil
}

func paginateVersions(heads map[string]*storage.Metadatas, versions []*storage.Metadatas, q versionListQuery) versionListPage {
	byKey := groupVersionsByKey(heads, versions, q.prefix)

	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var page versionListPage
	lastPrefix := ""

	emit := func(e versionListEntry) bool {
		if len(page.entries) >= q.maxKeys {
			page.isTruncated = true
			return false
		}

		page.entries = append(page.entries, e)
		if e.commonPrefix != "" {
			page.nextKeyMarker = e.commonPrefix
			page.nextVersionIDMarker = ""
		} else {
			page.nextKeyMarker = e.key
			page.nextVersionIDMarker = e.versionID
		}
		return true
	}

	for _, k := range keys {
		if q.keyMarker != "" && k < q.keyMarker {
			continue
		}

		if cp := versionCommonPrefix(k, q.prefix, q.delimiter); cp != "" {
			if cp == lastPrefix || (q.keyMarker != "" && cp <= q.keyMarker) {
				continue
			}
			if !emit(versionListEntry{commonPrefix: cp}) {
				break
			}
			lastPrefix = cp
			continue
		}

		if !emitKeyVersions(k, byKey[k], heads[k], q, emit) {
			break
		}
	}

	if !page.isTruncated {
		page.nextKeyMarker = ""
		page.nextVersionIDMarker = ""
	}

	return page
}

func emitKeyVersions(key string, versions []*storage.Metadatas, head *storage.Metadatas, q versionListQuery, emit func(versionListEntry) bool) bool {
	skipping := key == q.keyMarker

	for _, v := range versions {
		vid := v.VersionID
		if vid == "" {
			vid = nullVersionID
		}

		if skipping {
			if q.versionIDMarker != "" && vid == q.versionIDMarker {
				skipping = false
			}
			continue
		}

		entry := versionListEntry{
			key:       key,
			version:   v,
			versionID: vid,
			isLatest:  head != nil && head.VersionID == v.VersionID,
		}
		if !emit(entry) {
			return false
		}
	}

	return true
}

func groupVersionsByKey(heads map[string]*storage.Metadatas, versions []*storage.Metadatas, prefix string) map[string][]*storage.Metadatas {
	byKey := map[string][]*storage.Metadatas{}

	for _, m := range versions {
		if strings.HasPrefix(m.Key, prefix) {
			byKey[m.Key] = append(byKey[m.Key], m)
		}
	}

	for key, head := range heads {
		if head.VersionID == "" && strings.HasPrefix(key, prefix) {
			byKey[key] = append(byKey[key], head)
		}
	}

	for _, list := range byKey {
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].CreatedAt != list[j].CreatedAt {
				return list[i].CreatedAt > list[j].CreatedAt
			}
			return list[i].VersionID > list[j].VersionID
		})
	}

	return byKey
}

func versionCommonPrefix(key, prefix, delimiter string) string {
	if delimiter == "" {
		return ""
	}

	rest := strings.TrimPrefix(key, prefix)
	idx := strings.Index(rest, delimiter)
	if idx < 0 {
		return ""
	}

	return prefix + rest[:idx+len(delimiter)]
}
