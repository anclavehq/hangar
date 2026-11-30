package replication

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	signingAlgorithm  = "AWS4-HMAC-SHA256"
	unsignedPayload   = "UNSIGNED-PAYLOAD"
	amzDateLayout     = "20060102T150405Z"
	scopeDateLayout   = "20060102"
	defaultRegion     = "us-east-1"
	maxErrorBodyBytes = 64 << 10

	dialTimeout           = 10 * time.Second
	tlsHandshakeTimeout   = 10 * time.Second
	responseHeaderTimeout = 2 * time.Minute
	idleConnTimeout       = 90 * time.Second
)

var errEndpointInvalid = errors.New("endpoint must be an http or https URL without path, query or credentials")

type RemoteError struct {
	Status       int
	Code         string
	Message      string
	DeleteMarker bool
}

func (e *RemoteError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("target answered %d", e.Status)
	}
	return fmt.Sprintf("target answered %d %s: %s", e.Status, e.Code, e.Message)
}

func isDeleteMarkerAnswer(err error) bool {
	var remote *RemoteError
	return errors.As(err, &remote) && remote.DeleteMarker
}

func remoteStatus(err error) int {
	var remote *RemoteError
	if errors.As(err, &remote) {
		return remote.Status
	}
	return 0
}

type s3Client struct {
	endpoint  *url.URL
	bucket    string
	region    string
	accessKey string
	secretKey string
	http      *http.Client
	now       func() time.Time
}

func parseEndpoint(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errEndpointInvalid, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
		return nil, errEndpointInvalid
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}

func newHTTPClient(concurrency int) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = tlsHandshakeTimeout
	transport.ResponseHeaderTimeout = responseHeaderTimeout
	transport.IdleConnTimeout = idleConnTimeout
	transport.MaxIdleConnsPerHost = max(concurrency, 2)
	return &http.Client{Transport: transport}
}

type objectRequest struct {
	method  string
	key     string
	query   url.Values
	headers http.Header
	body    io.Reader
	size    int64
}

func (c *s3Client) do(ctx context.Context, r objectRequest) (*http.Response, error) {
	path := "/" + c.bucket
	if r.key != "" {
		path += "/" + r.key
	}

	u := *c.endpoint
	u.Path = path
	u.RawPath = encodeURIPath(path)
	u.RawQuery = encodeQuery(r.query)

	body := r.body
	if body == nil {
		body = http.NoBody
	}
	req, err := http.NewRequestWithContext(ctx, r.method, u.String(), body)
	if err != nil {
		return nil, fmt.Errorf("build %s request: %w", r.method, err)
	}
	if r.body != nil {
		req.ContentLength = r.size
	}
	for name, values := range r.headers {
		req.Header[name] = values
	}
	c.sign(req, u.RawPath, u.RawQuery)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", r.method, path, err)
	}
	if resp.StatusCode >= http.StatusBadRequest {
		defer resp.Body.Close()
		return nil, readRemoteError(resp)
	}
	return resp, nil
}

func (c *s3Client) sign(req *http.Request, encodedPath, encodedQuery string) {
	now := c.now().UTC()
	amzDate := now.Format(amzDateLayout)
	scopeDate := now.Format(scopeDateLayout)

	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", unsignedPayload)

	names := []string{"host"}
	values := map[string]string{"host": req.URL.Host}
	for name, vals := range req.Header {
		lower := strings.ToLower(name)
		if lower != "content-type" && !strings.HasPrefix(lower, "x-amz-") && !strings.HasPrefix(lower, "x-hangar-") {
			continue
		}
		trimmed := make([]string, len(vals))
		for i, v := range vals {
			trimmed[i] = strings.Join(strings.Fields(v), " ")
		}
		names = append(names, lower)
		values[lower] = strings.Join(trimmed, ",")
	}
	slices.Sort(names)

	var canonical strings.Builder
	canonical.WriteString(req.Method + "\n" + encodedPath + "\n" + encodedQuery + "\n")
	for _, name := range names {
		canonical.WriteString(name + ":" + values[name] + "\n")
	}
	signedHeaders := strings.Join(names, ";")
	canonical.WriteString("\n" + signedHeaders + "\n" + unsignedPayload)

	scope := scopeDate + "/" + c.region + "/s3/aws4_request"
	requestHash := sha256.Sum256([]byte(canonical.String()))
	stringToSign := signingAlgorithm + "\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(requestHash[:])

	key := hmacSHA256([]byte("AWS4"+c.secretKey), scopeDate)
	key = hmacSHA256(key, c.region)
	key = hmacSHA256(key, "s3")
	key = hmacSHA256(key, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(key, stringToSign))

	req.Header.Set("Authorization", signingAlgorithm+" Credential="+c.accessKey+"/"+scope+", SignedHeaders="+signedHeaders+", Signature="+signature)
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))
	return mac.Sum(nil)
}

func isUnreserved(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~'
}

func uriEncode(s string, keepSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isUnreserved(c) || keepSlash && c == '/' {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

func encodeURIPath(path string) string {
	return uriEncode(path, true)
}

func encodeQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}

	type pair struct{ key, value string }
	pairs := make([]pair, 0, len(q))
	for k, vals := range q {
		for _, v := range vals {
			pairs = append(pairs, pair{uriEncode(k, false), uriEncode(v, false)})
		}
	}
	slices.SortFunc(pairs, func(a, b pair) int {
		if c := strings.Compare(a.key, b.key); c != 0 {
			return c
		}
		return strings.Compare(a.value, b.value)
	})

	encoded := make([]string, len(pairs))
	for i, p := range pairs {
		encoded[i] = p.key + "=" + p.value
	}
	return strings.Join(encoded, "&")
}

type s3ErrorXML struct {
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
}

func readRemoteError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))

	remote := &RemoteError{Status: resp.StatusCode, DeleteMarker: resp.Header.Get("x-amz-delete-marker") == "true"}
	var parsed s3ErrorXML
	if xml.Unmarshal(raw, &parsed) == nil {
		remote.Code = parsed.Code
		remote.Message = parsed.Message
	}
	return remote
}

func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBodyBytes))
	resp.Body.Close()
}

type versioningXML struct {
	Status string `xml:"Status"`
}

func (c *s3Client) bucketVersioning(ctx context.Context) (string, error) {
	resp, err := c.do(ctx, objectRequest{method: http.MethodGet, query: url.Values{"versioning": {""}}})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var out versioningXML
	if err := xml.NewDecoder(io.LimitReader(resp.Body, maxErrorBodyBytes)).Decode(&out); err != nil {
		return "", fmt.Errorf("decode versioning of target bucket %s: %w", c.bucket, err)
	}
	return out.Status, nil
}

func (c *s3Client) headBucket(ctx context.Context) error {
	resp, err := c.do(ctx, objectRequest{method: http.MethodHead})
	if err != nil {
		return err
	}
	drain(resp)
	return nil
}

func (c *s3Client) putObject(ctx context.Context, key string, body io.Reader, size int64, headers http.Header) (string, error) {
	resp, err := c.do(ctx, objectRequest{method: http.MethodPut, key: key, headers: headers, body: body, size: size})
	if err != nil {
		return "", err
	}
	drain(resp)
	return resp.Header.Get("x-amz-version-id"), nil
}

func (c *s3Client) deleteObject(ctx context.Context, key, versionID string, headers http.Header) (string, error) {
	var query url.Values
	if versionID != "" {
		query = url.Values{"versionId": {versionID}}
	}

	resp, err := c.do(ctx, objectRequest{method: http.MethodDelete, key: key, query: query, headers: headers})
	if err != nil {
		return "", err
	}
	drain(resp)
	return resp.Header.Get("x-amz-version-id"), nil
}

type headResult struct {
	ETag         string
	Size         int64
	VersionID    string
	DeleteMarker bool
}

func (c *s3Client) headObject(ctx context.Context, key, versionID string) (headResult, error) {
	var query url.Values
	if versionID != "" {
		query = url.Values{"versionId": {versionID}}
	}

	resp, err := c.do(ctx, objectRequest{method: http.MethodHead, key: key, query: query})
	if err != nil {
		return headResult{DeleteMarker: isDeleteMarkerAnswer(err)}, err
	}
	drain(resp)

	size, _ := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64)
	return headResult{
		ETag:         strings.Trim(resp.Header.Get("ETag"), `"`),
		Size:         size,
		VersionID:    resp.Header.Get("x-amz-version-id"),
		DeleteMarker: resp.Header.Get("x-amz-delete-marker") == "true",
	}, nil
}

type initiateMultipartXML struct {
	UploadID string `xml:"UploadId"`
}

type completedPartXML struct {
	PartNumber int    `xml:"PartNumber"`
	ETag       string `xml:"ETag"`
}

type completeMultipartXML struct {
	XMLName xml.Name           `xml:"CompleteMultipartUpload"`
	Parts   []completedPartXML `xml:"Part"`
}

func (c *s3Client) createMultipart(ctx context.Context, key string, headers http.Header) (string, error) {
	resp, err := c.do(ctx, objectRequest{method: http.MethodPost, key: key, query: url.Values{"uploads": {""}}, headers: headers})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var out initiateMultipartXML
	if err := xml.NewDecoder(io.LimitReader(resp.Body, maxErrorBodyBytes)).Decode(&out); err != nil || out.UploadID == "" {
		return "", fmt.Errorf("decode multipart upload id for %s: %w", key, errors.Join(err, errors.New("no upload id")))
	}
	return out.UploadID, nil
}

func (c *s3Client) uploadPart(ctx context.Context, key, uploadID string, number int, body io.Reader, size int64, headers http.Header) (string, error) {
	query := url.Values{"partNumber": {strconv.Itoa(number)}, "uploadId": {uploadID}}
	resp, err := c.do(ctx, objectRequest{method: http.MethodPut, key: key, query: query, headers: headers, body: body, size: size})
	if err != nil {
		return "", err
	}
	drain(resp)
	return resp.Header.Get("ETag"), nil
}

func (c *s3Client) completeMultipart(ctx context.Context, key, uploadID string, parts []completedPartXML, headers http.Header) (string, error) {
	payload, err := xml.Marshal(completeMultipartXML{Parts: parts})
	if err != nil {
		return "", fmt.Errorf("encode multipart completion for %s: %w", key, err)
	}

	query := url.Values{"uploadId": {uploadID}}
	resp, err := c.do(ctx, objectRequest{method: http.MethodPost, key: key, query: query, headers: headers, body: bytes.NewReader(payload), size: int64(len(payload))})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	if err != nil {
		return "", fmt.Errorf("read multipart completion for %s: %w", key, err)
	}
	var failed s3ErrorXML
	if xml.Unmarshal(raw, &failed) == nil && failed.Code != "" {
		return "", &RemoteError{Status: resp.StatusCode, Code: failed.Code, Message: failed.Message}
	}
	return resp.Header.Get("x-amz-version-id"), nil
}

func (c *s3Client) abortMultipart(ctx context.Context, key, uploadID string) error {
	resp, err := c.do(ctx, objectRequest{method: http.MethodDelete, key: key, query: url.Values{"uploadId": {uploadID}}})
	if err != nil {
		return err
	}
	drain(resp)
	return nil
}
