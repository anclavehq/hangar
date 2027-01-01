package s3

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

const unfinishedPostBytes = 200 << 20

// sendUnfinishedPost sends the start of an anonymous form and keeps the connection open, so an
// answer proves the server did not wait for the rest.
func (s *s3TestServer) sendUnfinishedPost(t *testing.T, start []byte) (int, string) {
	t.Helper()

	conn, err := net.Dial("tcp", s.host)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(conn, "POST /nobucket HTTP/1.1\r\nHost: %s\r\nContent-Type: multipart/form-data; boundary=b\r\nContent-Length: %d\r\n\r\n", s.host, unfinishedPostBytes)
	if _, err := conn.Write(start); err != nil {
		t.Fatalf("write form: %v", err)
	}

	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no answer before the end of the form: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestPostUploadAnswersBeforeReadingTheFile(t *testing.T) {
	field := func(name, value string) string {
		return fmt.Sprintf("--b\r\nContent-Disposition: form-data; name=%q\r\n\r\n%s\r\n", name, value)
	}
	fileStart := "--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"f\"\r\n\r\n" + strings.Repeat("A", 32<<10)
	now := time.Now().UTC()
	unknownKey := field("policy", "e30=") + field("x-amz-signature", "00") + field("key", "k") +
		field("x-amz-algorithm", "AWS4-HMAC-SHA256") + field("x-amz-date", now.Format(postDateLayout)) +
		field("x-amz-credential", "unknown/"+now.Format("20060102")+"/us-east-1/s3/aws4_request")

	tests := []struct {
		name       string
		start      string
		wantStatus int
		wantCode   string
	}{
		{name: "no credentials", start: fileStart, wantStatus: http.StatusBadRequest, wantCode: "MalformedPOSTRequest"},
		{name: "unknown access key", start: unknownKey + fileStart, wantStatus: http.StatusForbidden, wantCode: "InvalidAccessKeyId"},
		{name: "endless field", start: field("x-amz-credential", strings.Repeat("A", 2*maxPostFieldsBytes)), wantStatus: http.StatusBadRequest, wantCode: "MaxPostPreDataLengthExceeded"},
		{name: "endless part header", start: "--b\r\nX-Padding: " + strings.Repeat("A", 2*maxPostFieldsBytes), wantStatus: http.StatusBadRequest, wantCode: "MaxPostPreDataLengthExceeded"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newS3TestServer(t)
			status, body := s.sendUnfinishedPost(t, []byte(tt.start))
			if status != tt.wantStatus || !strings.Contains(body, "<Code>"+tt.wantCode+"</Code>") {
				t.Fatalf("status=%d body=%s, want %d %s", status, body, tt.wantStatus, tt.wantCode)
			}
		})
	}
}

func TestPostUploadEnforcesPolicySizeRange(t *testing.T) {
	s := newS3TestServer(t)
	s.do(t, http.MethodPut, "/ranged", "", nil).Body.Close()

	tests := []struct {
		name string
		size int
		want int
	}{
		{name: "below", size: 9, want: http.StatusForbidden},
		{name: "lowest", size: 10, want: http.StatusNoContent},
		{name: "highest", size: 20, want: http.StatusNoContent},
		{name: "above", size: 21, want: http.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			form := postPolicyForm{key: "k", conditions: []interface{}{[]interface{}{"content-length-range", 10, 20}}}
			body, contentType := buildPostPolicyFormWith(t, s.key.AccessKeyID, s.key.SecretKey, "ranged", form, bytes.Repeat([]byte("x"), tt.size))
			resp, err := http.Post(s.url+"/ranged", contentType, body)
			if err != nil {
				t.Fatalf("post: %v", err)
			}
			resp.Body.Close()
			if resp.StatusCode != tt.want {
				t.Fatalf("status=%d, want %d", resp.StatusCode, tt.want)
			}
		})
	}
}

func TestReadPostFile(t *testing.T) {
	tests := []struct {
		name     string
		size     int
		limit    int64
		wantSize int64
		wantDisk bool
	}{
		{name: "empty", size: 0, limit: 10, wantSize: 0},
		{name: "in memory", size: 1000, limit: 1 << 30, wantSize: 1000},
		{name: "on disk", size: postFileMemoryBytes + 1000, limit: 1 << 30, wantSize: postFileMemoryBytes + 1000, wantDisk: true},
		{name: "stops past the limit", size: 1000, limit: 100, wantSize: 101},
		{name: "negative limit", size: 1000, limit: -5, wantSize: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := t.TempDir()
			t.Setenv("TMPDIR", tmp)
			content := bytes.Repeat([]byte("hangar"), tt.size/6+1)[:tt.size]

			file, err := readPostFile(bytes.NewReader(content), tt.limit)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if file.size != tt.wantSize || (file.spooled != nil) != tt.wantDisk {
				t.Fatalf("size=%d on disk=%v, want %d and %v", file.size, file.spooled != nil, tt.wantSize, tt.wantDisk)
			}

			got, err := io.ReadAll(file)
			if err != nil || !bytes.Equal(got, content[:tt.wantSize]) {
				t.Fatalf("content differs: %d bytes, %v", len(got), err)
			}
			if err := file.Close(); err != nil {
				t.Fatalf("close: %v", err)
			}
			if left, _ := os.ReadDir(tmp); len(left) != 0 {
				t.Fatalf("%d temporary files left", len(left))
			}
		})
	}
}

func TestPostUploadStoresEncodedFileAsSent(t *testing.T) {
	s := newS3TestServer(t)
	s.do(t, http.MethodPut, "/rawpart", "", nil).Body.Close()

	content := []byte("caf=C3=A9 =\r\nend")
	form, contentType := buildPostPolicyForm(t, s.key.AccessKeyID, s.key.SecretKey, "rawpart", "k", content)
	body := bytes.Replace(form.Bytes(), []byte("Content-Type: application/octet-stream\r\n"), []byte("Content-Type: text/plain\r\nContent-Transfer-Encoding: quoted-printable\r\n"), 1)
	if !bytes.Contains(body, []byte("quoted-printable")) {
		t.Fatal("the form has no encoded part")
	}

	resp, err := http.Post(s.url+"/rawpart", contentType, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	if status, got := statusOf(t, s.do(t, http.MethodGet, "/rawpart/k", "", nil)); status != http.StatusOK || string(got) != string(content) {
		t.Fatalf("status=%d content=%q, want %q", status, got, content)
	}
}
