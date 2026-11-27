package s3

import (
	"strconv"
	"sync"
	"unicode/utf8"
)

const maxPooledXMLBuffer = 1 << 20

type xmlAppender interface {
	appendXML(dst []byte) []byte
}

var xmlBufferPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 4096)
		return &b
	},
}

func acquireXMLBuffer() *[]byte {
	return xmlBufferPool.Get().(*[]byte)
}

func releaseXMLBuffer(bp *[]byte) {
	if cap(*bp) > maxPooledXMLBuffer {
		return
	}

	*bp = (*bp)[:0]
	xmlBufferPool.Put(bp)
}

func isXMLCharacter(r rune) bool {
	return r == 0x09 ||
		r == 0x0A ||
		r == 0x0D ||
		r >= 0x20 && r <= 0xD7FF ||
		r >= 0xE000 && r <= 0xFFFD ||
		r >= 0x10000 && r <= 0x10FFFF
}

func xmlASCIIEscape(b byte) string {
	switch b {
	case '"':
		return "&#34;"
	case '\'':
		return "&#39;"
	case '&':
		return "&amp;"
	case '<':
		return "&lt;"
	case '>':
		return "&gt;"
	case '\t':
		return "&#x9;"
	case '\n':
		return "&#xA;"
	case '\r':
		return "&#xD;"
	}

	if b < 0x20 {
		return "�"
	}

	return ""
}

var xmlPlainASCII = func() [utf8.RuneSelf]bool {
	var plain [utf8.RuneSelf]bool
	for b := range plain {
		plain[b] = xmlASCIIEscape(byte(b)) == ""
	}
	return plain
}()

func appendXMLEscaped(dst []byte, s string) []byte {
	last := 0
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			i++
			if xmlPlainASCII[b] {
				continue
			}

			esc := xmlASCIIEscape(b)

			dst = append(dst, s[last:i-1]...)
			dst = append(dst, esc...)
			last = i
			continue
		}

		r, width := utf8.DecodeRuneInString(s[i:])
		i += width
		if isXMLCharacter(r) && !(r == utf8.RuneError && width == 1) {
			continue
		}

		dst = append(dst, s[last:i-width]...)
		dst = append(dst, "�"...)
		last = i
	}

	return append(dst, s[last:]...)
}

func appendXMLElement(dst []byte, name, value string) []byte {
	dst = append(dst, '<')
	dst = append(dst, name...)
	dst = append(dst, '>')
	dst = appendXMLEscaped(dst, value)
	dst = append(dst, "</"...)
	dst = append(dst, name...)
	return append(dst, '>')
}

func appendXMLElementOmitEmpty(dst []byte, name, value string) []byte {
	if value == "" {
		return dst
	}

	return appendXMLElement(dst, name, value)
}

func appendXMLInt(dst []byte, name string, value int64) []byte {
	dst = append(dst, '<')
	dst = append(dst, name...)
	dst = append(dst, '>')
	dst = strconv.AppendInt(dst, value, 10)
	dst = append(dst, "</"...)
	dst = append(dst, name...)
	return append(dst, '>')
}

func appendXMLBool(dst []byte, name string, value bool) []byte {
	dst = append(dst, '<')
	dst = append(dst, name...)
	dst = append(dst, '>')
	dst = strconv.AppendBool(dst, value)
	dst = append(dst, "</"...)
	dst = append(dst, name...)
	return append(dst, '>')
}

func appendXMLOpenWithNamespace(dst []byte, name, xmlns string) []byte {
	dst = append(dst, '<')
	dst = append(dst, name...)
	dst = append(dst, ` xmlns="`...)
	dst = appendXMLEscaped(dst, xmlns)
	return append(dst, `">`...)
}

func appendXMLClose(dst []byte, name string) []byte {
	dst = append(dst, "</"...)
	dst = append(dst, name...)
	return append(dst, '>')
}

func appendListContents(dst []byte, contents []Contents) []byte {
	for i := range contents {
		entry := &contents[i]
		dst = append(dst, "<Contents>"...)
		dst = appendXMLElement(dst, "Key", entry.Key)
		dst = appendXMLElement(dst, "LastModified", entry.LastModified)
		dst = appendXMLElement(dst, "ETag", entry.ETag)
		dst = appendXMLInt(dst, "Size", entry.Size)
		dst = appendXMLElement(dst, "StorageClass", entry.StorageClass)
		dst = append(dst, "</Contents>"...)
	}

	return dst
}

func appendCommonPrefixes(dst []byte, prefixes []CommonPrefix) []byte {
	for i := range prefixes {
		dst = append(dst, "<CommonPrefixes>"...)
		dst = appendXMLElement(dst, "Prefix", prefixes[i].Prefix)
		dst = append(dst, "</CommonPrefixes>"...)
	}

	return dst
}

func (r ListBucketResultV2) appendXML(dst []byte) []byte {
	dst = appendXMLOpenWithNamespace(dst, "ListBucketResult", r.Xmlns)
	dst = appendXMLElement(dst, "Name", r.Name)
	dst = appendXMLElement(dst, "Prefix", r.Prefix)
	dst = appendXMLElementOmitEmpty(dst, "Delimiter", r.Delimiter)
	dst = appendXMLInt(dst, "KeyCount", int64(r.KeyCount))
	dst = appendXMLInt(dst, "MaxKeys", int64(r.MaxKeys))
	dst = appendXMLBool(dst, "IsTruncated", r.IsTruncated)
	dst = appendXMLElementOmitEmpty(dst, "ContinuationToken", r.ContinuationToken)
	dst = appendXMLElementOmitEmpty(dst, "NextContinuationToken", r.NextContinuationToken)
	dst = appendXMLElementOmitEmpty(dst, "StartAfter", r.StartAfter)
	dst = appendXMLElementOmitEmpty(dst, "EncodingType", r.EncodingType)
	dst = appendListContents(dst, r.Contents)
	dst = appendCommonPrefixes(dst, r.CommonPrefixes)
	return appendXMLClose(dst, "ListBucketResult")
}

func (r ListBucketResultV1) appendXML(dst []byte) []byte {
	dst = appendXMLOpenWithNamespace(dst, "ListBucketResult", r.Xmlns)
	dst = appendXMLElement(dst, "Name", r.Name)
	dst = appendXMLElement(dst, "Prefix", r.Prefix)
	dst = appendXMLElement(dst, "Marker", r.Marker)
	dst = appendXMLElementOmitEmpty(dst, "NextMarker", r.NextMarker)
	dst = appendXMLInt(dst, "MaxKeys", int64(r.MaxKeys))
	dst = appendXMLElementOmitEmpty(dst, "Delimiter", r.Delimiter)
	dst = appendXMLElementOmitEmpty(dst, "EncodingType", r.EncodingType)
	dst = appendXMLBool(dst, "IsTruncated", r.IsTruncated)
	dst = appendListContents(dst, r.Contents)
	dst = appendCommonPrefixes(dst, r.CommonPrefixes)
	return appendXMLClose(dst, "ListBucketResult")
}

func (e ErrorXML) appendXML(dst []byte) []byte {
	dst = append(dst, "<Error>"...)
	dst = appendXMLElement(dst, "Code", e.Code)
	dst = appendXMLElement(dst, "Message", e.Message)
	dst = appendXMLElementOmitEmpty(dst, "Resource", e.Resource)
	dst = appendXMLElementOmitEmpty(dst, "RequestId", e.RequestID)
	dst = appendXMLElementOmitEmpty(dst, "BucketName", e.BucketName)
	dst = appendXMLElementOmitEmpty(dst, "Key", e.Key)
	return append(dst, "</Error>"...)
}
