package s3

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/valyala/fasthttp"
)

const (
	signingAlgorithm        = "AWS4-HMAC-SHA256"
	scopeTerminator         = "aws4_request"
	scopeService            = "s3"
	scopeServiceSTS         = "sts"
	maxClockSkew            = 15 * time.Minute
	maxPresignExpirySeconds = 604800

	headerAuthorization = "Authorization"
	headerAmzDate       = "X-Amz-Date"
	headerDate          = "Date"
	headerContentSHA256 = "X-Amz-Content-Sha256"
	headerHost          = "Host"

	PayloadUnsigned                 = "UNSIGNED-PAYLOAD"
	PayloadStreaming                = "STREAMING-AWS4-HMAC-SHA256-PAYLOAD"
	PayloadStreamingTrailer         = "STREAMING-AWS4-HMAC-SHA256-PAYLOAD-TRAILER"
	PayloadStreamingUnsignedTrailer = "STREAMING-UNSIGNED-PAYLOAD-TRAILER"
	emptyStringSHA256               = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

	amzHeaderPrefix      = "x-amz-"
	scopeDateLayout      = "20060102"
	signatureQueryParam  = "X-Amz-Signature"
	upperHexDigits       = "0123456789ABCDEF"
	sha256BlockSize      = 64
	signingBufferInitCap = 1024
	canonicalQueryStack  = 16
)

var (
	ErrSigV4Malformed          = errors.New("sigv4: malformed authorization header")
	ErrSigV4BadSignature       = errors.New("sigv4: signature mismatch")
	ErrSigV4UnknownKey         = errors.New("sigv4: unknown access key id")
	ErrSigV4ClockSkew          = errors.New("sigv4: request time too skewed")
	ErrSigV4MissingDate        = errors.New("sigv4: missing X-Amz-Date or Date header")
	ErrSigV4MissingPayloadHash = errors.New("sigv4: missing X-Amz-Content-Sha256 header")
	ErrSigV4Expired            = errors.New("sigv4: presigned URL expired")
	ErrSigV4ExpiresOutOfRange  = errors.New("sigv4: X-Amz-Expires out of range")
	ErrSigV4UnsignedHeaders    = errors.New("sigv4: there were headers present in the request which were not signed")
	ErrSigV4HostNotSigned      = errors.New("sigv4: host header must be signed")
	ErrSigV4ScopeDate          = errors.New("sigv4: credential scope date does not match X-Amz-Date")
)

var cryptographicallyBoundHeaders = []string{
	"x-amz-content-sha256",
	"x-amz-date",
}

var presignSensitiveHeaderPrefixes = []string{
	"x-amz-acl",
	"x-amz-bypass-governance-retention",
	"x-amz-copy-source",
	"x-amz-grant-",
	"x-amz-metadata-directive",
	"x-amz-object-lock-",
	"x-amz-server-side-encryption",
	"x-amz-tagging",
	"x-amz-website-redirect-location",
	"x-hangar-",
}

type AuthHeader struct {
	AccessKeyID    string
	Date           string
	Region         string
	Service        string
	SignedHeaders  []string
	Signature      string
	Streaming      bool
	Trailer        bool
	UnsignedChunks bool
	AmzDate        string
	SigningKey     []byte
}

type Request struct {
	Method   string
	Path     string
	RawQuery string
	Headers  http.Header

	source headerSource
}

type headerSource interface {
	first(name string) string
	appendCanonicalValues(dst []byte, lowerName string) []byte
	visitNames(visit func(name []byte))
}

func (r *Request) headerSource() headerSource {
	if r.source != nil {
		return r.source
	}
	return httpHeaderSource(r.Headers)
}

type httpHeaderSource http.Header

func (h httpHeaderSource) first(name string) string {
	return http.Header(h).Get(name)
}

func (h httpHeaderSource) appendCanonicalValues(dst []byte, lowerName string) []byte {
	for i, v := range http.Header(h).Values(http.CanonicalHeaderKey(lowerName)) {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = appendCollapsedWhitespace(dst, strings.TrimSpace(v))
	}
	return dst
}

func (h httpHeaderSource) visitNames(visit func(name []byte)) {
	for name := range h {
		visit([]byte(name))
	}
}

type fasthttpHeaderSource struct {
	req *fasthttp.Request
}

func (s fasthttpHeaderSource) first(name string) string {
	return string(s.req.Header.Peek(name))
}

func (s fasthttpHeaderSource) appendCanonicalValues(dst []byte, lowerName string) []byte {
	found := false
	for name, value := range s.req.Header.All() {
		if !equalFoldASCII(name, lowerName) {
			continue
		}

		if found {
			dst = append(dst, ',')
		}
		dst = appendCollapsedWhitespace(dst, bytes.TrimSpace(value))
		found = true
	}

	if !found && lowerName == "host" {
		dst = appendCollapsedWhitespace(dst, bytes.TrimSpace(s.req.Host()))
	}

	return dst
}

func (s fasthttpHeaderSource) visitNames(visit func(name []byte)) {
	for name := range s.req.Header.All() {
		visit(name)
	}
}

func RequestFromHTTP(r *http.Request) *Request {
	h := r.Header.Clone()
	if h.Get(headerHost) == "" && r.Host != "" {
		h.Set(headerHost, r.Host)
	}
	return &Request{
		Method:   r.Method,
		Path:     r.URL.Path,
		RawQuery: r.URL.RawQuery,
		Headers:  h,
	}
}

func ParseAuthorization(value string) (*AuthHeader, error) {
	if value == "" {
		return nil, ErrSigV4Malformed
	}

	if !strings.HasPrefix(value, signingAlgorithm+" ") {
		return nil, ErrSigV4Malformed
	}

	rest := strings.TrimSpace(value[len(signingAlgorithm):])
	out := &AuthHeader{}
	var seenCredential, seenSignedHeaders, seenSignature bool

	for more := true; more; {
		var part string
		part, rest, more = strings.Cut(rest, ",")

		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			return nil, ErrSigV4Malformed
		}

		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)

		switch k {
		case "Credential":
			seenCredential = true
			if !parseCredentialScope(v, out) {
				return nil, ErrSigV4Malformed
			}

		case "SignedHeaders":
			seenSignedHeaders = true
			if v == "" {
				return nil, ErrSigV4Malformed
			}
			out.SignedHeaders = strings.Split(v, ";")

		case "Signature":
			seenSignature = true
			out.Signature = v
		}
	}

	if !seenCredential || !seenSignedHeaders || !seenSignature {
		return nil, ErrSigV4Malformed
	}

	if out.AccessKeyID == "" || out.Signature == "" || len(out.SignedHeaders) == 0 {
		return nil, ErrSigV4Malformed
	}

	return out, nil
}

func parseCredentialScope(credential string, out *AuthHeader) bool {
	if strings.Count(credential, "/") != 4 {
		return false
	}

	accessKeyID, rest, _ := strings.Cut(credential, "/")
	date, rest, _ := strings.Cut(rest, "/")
	region, rest, _ := strings.Cut(rest, "/")
	service, terminator, _ := strings.Cut(rest, "/")

	out.AccessKeyID = accessKeyID
	out.Date = date
	out.Region = region
	out.Service = service

	return terminator == scopeTerminator
}

func canonicalURI(path string) string {
	return string(appendCanonicalURI(nil, path))
}

func appendCanonicalURI(dst []byte, path string) []byte {
	if path == "" {
		return append(dst, '/')
	}
	return appendURIEncoded(dst, path, false)
}

func canonicalQuery(raw string) string {
	return string(appendCanonicalQuery(nil, raw, ""))
}

type queryPair struct {
	key   string
	value string
}

func compareQueryPairs(a, b queryPair) int {
	if c := strings.Compare(a.key, b.key); c != 0 {
		return c
	}
	return strings.Compare(a.value, b.value)
}

func appendCanonicalQuery(dst []byte, raw, excludeParam string) []byte {
	if raw == "" {
		return dst
	}

	var stack [canonicalQueryStack]queryPair
	items := stack[:0]

	for rest := raw; rest != ""; {
		var p string
		p, rest, _ = strings.Cut(rest, "&")
		if p == "" || isQueryParam(p, excludeParam) {
			continue
		}

		k, v, _ := strings.Cut(p, "=")

		kd, err := url.QueryUnescape(k)
		if err != nil {
			kd = k
		}

		vd, err := url.QueryUnescape(v)
		if err != nil {
			vd = v
		}

		items = append(items, queryPair{key: uriEncode(kd, true), value: uriEncode(vd, true)})
	}

	slices.SortStableFunc(items, compareQueryPairs)

	for i, it := range items {
		if i > 0 {
			dst = append(dst, '&')
		}
		dst = append(dst, it.key...)
		dst = append(dst, '=')
		dst = append(dst, it.value...)
	}

	return dst
}

func isQueryParam(pair, name string) bool {
	if name == "" {
		return false
	}
	return pair == name || len(pair) > len(name) && pair[len(name)] == '=' && pair[:len(name)] == name
}

func queryFirst(raw, name string) string {
	for rest := raw; rest != ""; {
		var pair string
		pair, rest, _ = strings.Cut(rest, "&")
		if pair == "" || strings.Contains(pair, ";") {
			continue
		}

		k, v, _ := strings.Cut(pair, "=")

		key, err := url.QueryUnescape(k)
		if err != nil || key != name {
			continue
		}

		value, err := url.QueryUnescape(v)
		if err != nil {
			continue
		}

		return value
	}

	return ""
}

func isURIUnreserved(c byte, encodeSlash bool) bool {
	switch {
	case (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9'):
		return true
	case c == '-' || c == '_' || c == '.' || c == '~':
		return true
	case c == '/':
		return !encodeSlash
	default:
		return false
	}
}

func uriEncode(s string, encodeSlash bool) string {
	escapes := 0
	for i := 0; i < len(s); i++ {
		if !isURIUnreserved(s[i], encodeSlash) {
			escapes++
		}
	}

	if escapes == 0 {
		return s
	}

	var b strings.Builder
	b.Grow(len(s) + 2*escapes)

	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isURIUnreserved(c, encodeSlash) {
			continue
		}

		b.WriteString(s[start:i])
		b.Write([]byte{'%', upperHexDigits[c>>4], upperHexDigits[c&0x0f]})
		start = i + 1
	}
	b.WriteString(s[start:])

	return b.String()
}

func appendURIEncoded(dst []byte, s string, encodeSlash bool) []byte {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isURIUnreserved(c, encodeSlash) {
			dst = append(dst, c)
			continue
		}
		dst = append(dst, '%', upperHexDigits[c>>4], upperHexDigits[c&0x0f])
	}
	return dst
}

func normalizeSignedHeaders(signed []string) []string {
	if isNormalizedSignedHeaders(signed) {
		return signed
	}

	lowSigned := make([]string, len(signed))
	for i, s := range signed {
		lowSigned[i] = strings.ToLower(strings.TrimSpace(s))
	}

	sort.Strings(lowSigned)
	return lowSigned
}

func isNormalizedSignedHeaders(signed []string) bool {
	for i, s := range signed {
		if i > 0 && signed[i-1] > s {
			return false
		}
		for j := 0; j < len(s); j++ {
			c := s[j]
			if c >= 'A' && c <= 'Z' || c == ' ' || c == '\t' || c >= 0x80 {
				return false
			}
		}
		if strings.TrimSpace(s) != s {
			return false
		}
	}
	return true
}

func appendCanonicalHeaders(dst []byte, src headerSource, lowSigned []string) ([]byte, error) {
	for _, name := range lowSigned {
		dst = append(dst, name...)
		dst = append(dst, ':')

		start := len(dst)
		dst = src.appendCanonicalValues(dst, name)
		if len(dst) == start {
			return dst, fmt.Errorf("%w: signed header %q missing", ErrSigV4Malformed, name)
		}

		dst = append(dst, '\n')
	}

	return dst, nil
}

func collapseWhitespace(s string) string {
	return string(appendCollapsedWhitespace(nil, strings.TrimSpace(s)))
}

func appendCollapsedWhitespace[T string | []byte](dst []byte, s T) []byte {
	prevSpace := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == ' ' || c == '\t' {
			if !prevSpace {
				dst = append(dst, ' ')
				prevSpace = true
			}
			continue
		}

		prevSpace = false
		dst = append(dst, c)
	}

	return dst
}

func equalFoldASCII(b []byte, lower string) bool {
	if len(b) != len(lower) {
		return false
	}

	for i := 0; i < len(b); i++ {
		c := b[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}

	return true
}

func hasPrefixFoldASCII(b []byte, lowerPrefix string) bool {
	return len(b) >= len(lowerPrefix) && equalFoldASCII(b[:len(lowerPrefix)], lowerPrefix)
}

func appendSignedHeadersList(dst []byte, lowSigned []string) []byte {
	for i, name := range lowSigned {
		if i > 0 {
			dst = append(dst, ';')
		}
		dst = append(dst, name...)
	}
	return dst
}

func appendCanonicalRequest(dst []byte, r *Request, lowSigned []string, payloadHash, excludeQueryParam string) ([]byte, error) {
	dst = append(dst, r.Method...)
	dst = append(dst, '\n')
	dst = appendCanonicalURI(dst, r.Path)
	dst = append(dst, '\n')
	dst = appendCanonicalQuery(dst, r.RawQuery, excludeQueryParam)
	dst = append(dst, '\n')

	dst, err := appendCanonicalHeaders(dst, r.headerSource(), lowSigned)
	if err != nil {
		return dst, err
	}

	dst = append(dst, '\n')
	dst = appendSignedHeadersList(dst, lowSigned)
	dst = append(dst, '\n')
	dst = append(dst, payloadHash...)

	return dst, nil
}

func CanonicalRequest(r *Request, signedHeaders []string, payloadHash string) (string, string, error) {
	lowSigned := normalizeSignedHeaders(signedHeaders)

	cr, err := appendCanonicalRequest(nil, r, lowSigned, payloadHash, "")
	if err != nil {
		return "", "", err
	}

	return string(cr), strings.Join(lowSigned, ";"), nil
}

func containsHeaderName(lowSigned []string, name []byte) bool {
	for _, s := range lowSigned {
		if equalFoldASCII(name, s) {
			return true
		}
	}
	return false
}

func requireSignedHost(lowSigned []string) error {
	if !slices.Contains(lowSigned, "host") {
		return ErrSigV4HostNotSigned
	}
	return nil
}

func unsignedHeaders(src headerSource, lowSigned []string, mustBeSigned func(name []byte) bool) []string {
	var out []string
	src.visitNames(func(name []byte) {
		if !mustBeSigned(name) || containsHeaderName(lowSigned, name) {
			return
		}

		lower := strings.ToLower(string(name))
		if !slices.Contains(out, lower) {
			out = append(out, lower)
		}
	})
	sort.Strings(out)
	return out
}

func isAmzHeaderRequiringSignature(name []byte) bool {
	if !hasPrefixFoldASCII(name, amzHeaderPrefix) {
		return false
	}
	for _, bound := range cryptographicallyBoundHeaders {
		if equalFoldASCII(name, bound) {
			return false
		}
	}
	return true
}

func isPresignSensitiveHeader(name []byte) bool {
	for _, prefix := range presignSensitiveHeaderPrefixes {
		if hasPrefixFoldASCII(name, prefix) {
			return true
		}
	}
	return false
}

func checkScopeDate(scopeDate string, requestTime time.Time) error {
	var buf [len(scopeDateLayout)]byte
	want := requestTime.UTC().AppendFormat(buf[:0], scopeDateLayout)
	if scopeDate != string(want) {
		return fmt.Errorf("%w: scope %q, request %q", ErrSigV4ScopeDate, scopeDate, want)
	}
	return nil
}

func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func StringToSign(amzDate, date, region, service, canonicalReqHash string) string {
	return string(appendStringToSign(nil, amzDate, date, region, service, canonicalReqHash))
}

func appendStringToSign[T string | []byte](dst []byte, amzDate, date, region, service string, canonicalReqHash T) []byte {
	dst = append(dst, signingAlgorithm...)
	dst = append(dst, '\n')
	dst = append(dst, amzDate...)
	dst = append(dst, '\n')
	dst = append(dst, date...)
	dst = append(dst, '/')
	dst = append(dst, region...)
	dst = append(dst, '/')
	dst = append(dst, service...)
	dst = append(dst, '/')
	dst = append(dst, scopeTerminator...)
	dst = append(dst, '\n')
	dst = append(dst, canonicalReqHash...)
	return dst
}

var signingBufferPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, signingBufferInitCap)
		return &b
	},
}

func hmacSHA256Sum[T string | []byte](key []byte, data T) [sha256.Size]byte {
	if len(key) > sha256BlockSize {
		hashed := sha256.Sum256(key)
		key = hashed[:]
	}

	bp := signingBufferPool.Get().(*[]byte)
	buf := (*bp)[:0]

	var pad [sha256BlockSize]byte
	copy(pad[:], key)
	for i := range pad {
		pad[i] ^= 0x36
	}
	buf = append(buf, pad[:]...)
	buf = append(buf, data...)
	inner := sha256.Sum256(buf)

	*bp = buf[:0]
	signingBufferPool.Put(bp)

	var outer [sha256BlockSize + sha256.Size]byte
	copy(outer[:], key)
	for i := 0; i < sha256BlockSize; i++ {
		outer[i] ^= 0x5c
	}
	copy(outer[sha256BlockSize:], inner[:])

	return sha256.Sum256(outer[:])
}

func hmacSHA256(key, data []byte) []byte {
	sum := hmacSHA256Sum(key, data)
	return sum[:]
}

type signingKeyScope struct {
	secret  string
	date    string
	region  string
	service string
}

const (
	signingKeyCacheMaxEntries = 1024
	cachedRegionMaxBytes      = 64
)

var (
	signingKeysMu sync.RWMutex
	signingKeys   = make(map[signingKeyScope][]byte)
)

func DeriveSigningKey(secret, date, region, service string) []byte {
	if len(region) > cachedRegionMaxBytes {
		return deriveSigningKey(secret, date, region, service)
	}

	scope := signingKeyScope{secret: secret, date: date, region: region, service: service}

	signingKeysMu.RLock()
	key, ok := signingKeys[scope]
	signingKeysMu.RUnlock()
	if ok {
		return key
	}

	key = deriveSigningKey(secret, date, region, service)

	signingKeysMu.Lock()
	if len(signingKeys) >= signingKeyCacheMaxEntries {
		clear(signingKeys)
	}
	signingKeys[scope] = key
	signingKeysMu.Unlock()

	return key
}

func deriveSigningKey(secret, date, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secret), []byte(date))
	kRegion := hmacSHA256(kDate, []byte(region))
	kService := hmacSHA256(kRegion, []byte(service))
	return hmacSHA256(kService, []byte(scopeTerminator))
}

func Sign(stringToSign string, signingKey []byte) string {
	sig := signHex(stringToSign, signingKey)
	return string(sig[:])
}

func signHex[T string | []byte](stringToSign T, signingKey []byte) [2 * sha256.Size]byte {
	sum := hmacSHA256Sum(signingKey, stringToSign)

	var out [2 * sha256.Size]byte
	hex.Encode(out[:], sum[:])
	return out
}

func signatureMatches(expected []byte, got string) bool {
	if len(expected) != len(got) {
		return false
	}

	var diff byte
	for i := range expected {
		diff |= expected[i] ^ got[i]
	}
	return subtle.ConstantTimeByteEq(diff, 0) == 1
}

func computeSignature(r *Request, lowSigned []string, payloadHash, excludeQueryParam, amzDate string, ah *AuthHeader, key []byte) ([2 * sha256.Size]byte, error) {
	bp := signingBufferPool.Get().(*[]byte)
	defer func() {
		*bp = (*bp)[:0]
		signingBufferPool.Put(bp)
	}()

	cr, err := appendCanonicalRequest((*bp)[:0], r, lowSigned, payloadHash, excludeQueryParam)
	*bp = cr
	if err != nil {
		return [2 * sha256.Size]byte{}, err
	}

	crSum := sha256.Sum256(cr)
	var crHex [2 * sha256.Size]byte
	hex.Encode(crHex[:], crSum[:])

	sts := appendStringToSign(cr[:0], amzDate, ah.Date, ah.Region, ah.Service, crHex[:])
	*bp = sts

	return signHex(sts, key), nil
}

func parseAmzDate(s string) (time.Time, error) {
	if t, err := time.Parse("20060102T150405Z", s); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC1123, s)
}

type SecretLookup func(accessKeyID string) (secret string, err error)

func Verify(r *Request, lookup SecretLookup, now time.Time) (*AuthHeader, error) {
	return verify(r, lookup, now, scopeService)
}

// VerifySTS verifies a header-signed request for the STS endpoint, whose credential scope names
// the sts service. It is the only entry point that accepts that scope, and it takes no presigned
// URLs.
func VerifySTS(r *Request, lookup SecretLookup, now time.Time) (*AuthHeader, error) {
	return verify(r, lookup, now, scopeServiceSTS)
}

func verify(r *Request, lookup SecretLookup, now time.Time, service string) (*AuthHeader, error) {
	src := r.headerSource()

	authVal := src.first(headerAuthorization)
	if authVal == "" && queryFirst(r.RawQuery, signatureQueryParam) != "" {
		if service != scopeService {
			return nil, fmt.Errorf("%w: presigned requests are not accepted here", ErrSigV4Malformed)
		}
		return verifyPresigned(r, lookup, now)
	}

	ah, err := ParseAuthorization(authVal)
	if err != nil {
		return nil, err
	}
	if ah.Service != service {
		return nil, fmt.Errorf("%w: wrong service %q", ErrSigV4Malformed, ah.Service)
	}

	amzDate := src.first(headerAmzDate)
	if amzDate == "" {
		amzDate = src.first(headerDate)
	}
	if amzDate == "" {
		return nil, ErrSigV4MissingDate
	}

	t, err := parseAmzDate(amzDate)
	if err != nil {
		return nil, fmt.Errorf("%w: bad date %q", ErrSigV4Malformed, amzDate)
	}

	if err := checkScopeDate(ah.Date, t); err != nil {
		return nil, err
	}

	lowSigned := normalizeSignedHeaders(ah.SignedHeaders)
	if err := requireSignedHost(lowSigned); err != nil {
		return nil, err
	}
	if missing := unsignedHeaders(src, lowSigned, isAmzHeaderRequiringSignature); len(missing) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrSigV4UnsignedHeaders, strings.Join(missing, ", "))
	}

	if !now.IsZero() {
		diff := now.Sub(t)
		if diff < 0 {
			diff = -diff
		}
		if diff > maxClockSkew {
			return nil, ErrSigV4ClockSkew
		}
	}

	payloadHash := src.first(headerContentSHA256)
	if payloadHash == "" {
		return nil, ErrSigV4MissingPayloadHash
	}
	switch payloadHash {
	case PayloadStreaming:
		ah.Streaming = true
	case PayloadStreamingTrailer:
		ah.Streaming = true
		ah.Trailer = true
	case PayloadStreamingUnsignedTrailer:
		ah.Streaming = true
		ah.Trailer = true
		ah.UnsignedChunks = true
	}

	secret, err := lookup(ah.AccessKeyID)
	if err != nil {
		return nil, ErrSigV4UnknownKey
	}

	key := DeriveSigningKey(secret, ah.Date, ah.Region, ah.Service)
	expected, err := computeSignature(r, lowSigned, payloadHash, "", amzDate, ah, key)
	if err != nil {
		return nil, err
	}

	if !signatureMatches(expected[:], ah.Signature) {
		return nil, ErrSigV4BadSignature
	}

	if ah.Streaming {
		ah.AmzDate = amzDate
		ah.SigningKey = key
	}

	return ah, nil
}

func verifyPresigned(r *Request, lookup SecretLookup, now time.Time) (*AuthHeader, error) {
	if queryFirst(r.RawQuery, "X-Amz-Algorithm") != signingAlgorithm {
		return nil, ErrSigV4Malformed
	}

	ah := &AuthHeader{Signature: queryFirst(r.RawQuery, signatureQueryParam)}
	if !parseCredentialScope(queryFirst(r.RawQuery, "X-Amz-Credential"), ah) {
		return nil, ErrSigV4Malformed
	}
	if ah.Service != scopeService {
		return nil, fmt.Errorf("%w: wrong service %q", ErrSigV4Malformed, ah.Service)
	}

	signedHeadersRaw := queryFirst(r.RawQuery, "X-Amz-SignedHeaders")
	if signedHeadersRaw == "" {
		return nil, ErrSigV4Malformed
	}
	ah.SignedHeaders = strings.Split(signedHeadersRaw, ";")

	amzDate := queryFirst(r.RawQuery, "X-Amz-Date")
	if amzDate == "" {
		return nil, ErrSigV4MissingDate
	}

	t, err := parseAmzDate(amzDate)
	if err != nil {
		return nil, fmt.Errorf("%w: bad date %q", ErrSigV4Malformed, amzDate)
	}

	if err := checkScopeDate(ah.Date, t); err != nil {
		return nil, err
	}

	src := r.headerSource()
	lowSigned := normalizeSignedHeaders(ah.SignedHeaders)
	if err := requireSignedHost(lowSigned); err != nil {
		return nil, err
	}
	if missing := unsignedHeaders(src, lowSigned, isPresignSensitiveHeader); len(missing) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrSigV4UnsignedHeaders, strings.Join(missing, ", "))
	}

	expiresStr := queryFirst(r.RawQuery, "X-Amz-Expires")
	if expiresStr == "" {
		return nil, ErrSigV4Malformed
	}

	expInt, err := strconv.Atoi(expiresStr)
	if err != nil || expInt < 1 || expInt > maxPresignExpirySeconds {
		return nil, ErrSigV4ExpiresOutOfRange
	}
	expSec := time.Duration(expInt) * time.Second

	if !now.IsZero() && now.After(t.Add(expSec)) {
		return nil, ErrSigV4Expired
	}

	if !now.IsZero() {
		diff := now.Sub(t)
		if diff < 0 {
			diff = -diff
		}
		if diff > maxClockSkew && now.Before(t) {
			return nil, ErrSigV4ClockSkew
		}
	}

	secret, err := lookup(ah.AccessKeyID)
	if err != nil {
		return nil, ErrSigV4UnknownKey
	}

	key := DeriveSigningKey(secret, ah.Date, ah.Region, ah.Service)
	expected, err := computeSignature(r, lowSigned, PayloadUnsigned, signatureQueryParam, amzDate, ah, key)
	if err != nil {
		return nil, err
	}

	if !signatureMatches(expected[:], ah.Signature) {
		return nil, ErrSigV4BadSignature
	}

	return ah, nil
}
