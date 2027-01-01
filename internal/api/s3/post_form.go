package s3

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"os"
	"strings"

	"github.com/gofiber/fiber/v2"
)

const (
	maxPostFieldsBytes  = 64 << 10
	maxPostFileBytes    = 5 << 30
	postFileMemoryBytes = 16 << 20
)

var errPostFieldsTooLarge = fmt.Errorf("the form fields before the file exceed %d bytes", maxPostFieldsBytes)

type cappedReader struct {
	r    io.Reader
	left int64
}

func (c *cappedReader) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, errPostFieldsTooLarge
	}

	n, err := c.r.Read(p[:min(int64(len(p)), c.left)])
	c.left -= int64(n)
	return n, err
}

// postForm holds the fields sent before the file. The file is the last field of the form, as in
// S3, so the signature is checked before any of its content is read.
type postForm struct {
	values map[string][]string
	file   *multipart.Part
}

func readPostForm(c *fiber.Ctx) (*postForm, error) {
	boundary := c.Request().Header.MultipartFormBoundary()
	body := c.Request().BodyStream()
	if len(boundary) == 0 || body == nil {
		return nil, errors.New("the request is not a multipart form")
	}

	capped := &cappedReader{r: body, left: maxPostFieldsBytes}
	parts := multipart.NewReader(capped, string(boundary))
	form := &postForm{values: map[string][]string{}}

	for {
		part, err := parts.NextRawPart()
		if errors.Is(err, io.EOF) {
			return form, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read form: %w", err)
		}

		if part.FileName() != "" || strings.EqualFold(part.FormName(), "file") {
			capped.left = math.MaxInt64
			form.file = part
			return form, nil
		}

		value, err := io.ReadAll(part)
		if err != nil {
			return nil, fmt.Errorf("read form field %q: %w", part.FormName(), err)
		}
		name := strings.ToLower(part.FormName())
		form.values[name] = append(form.values[name], string(value))
	}
}

func (f *postForm) get(name string) string {
	if v := f.values[strings.ToLower(name)]; len(v) > 0 {
		return v[0]
	}
	return ""
}

type postSizeRange struct {
	min int64
	max int64
}

func (r postSizeRange) allows(size int64) bool {
	return size >= r.min && size <= r.max
}

func policySizeRange(conditions []json.RawMessage) (postSizeRange, error) {
	allowed := postSizeRange{max: maxPostFileBytes}
	for _, raw := range conditions {
		var condition []any
		if err := json.Unmarshal(raw, &condition); err != nil || len(condition) == 0 || condition[0] != "content-length-range" {
			continue
		}
		if len(condition) != 3 {
			return postSizeRange{}, errors.New("malformed content-length-range")
		}

		low, _ := toInt64(condition[1])
		high, _ := toInt64(condition[2])
		allowed.min = max(allowed.min, low)
		allowed.max = min(allowed.max, high)
	}
	return allowed, nil
}

type postFile struct {
	io.Reader
	size    int64
	spooled *os.File
}

// readPostFile stores the file to learn its size, in memory first and then on the temporary disk.
// It stops one byte past limit, so the caller sees that the file is too large.
func readPostFile(src io.Reader, limit int64) (*postFile, error) {
	src = io.LimitReader(src, max(limit, 0)+1)

	var head bytes.Buffer
	size, err := io.CopyN(&head, src, postFileMemoryBytes)
	if errors.Is(err, io.EOF) {
		return &postFile{Reader: &head, size: size}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read form file: %w", err)
	}

	spooled, err := os.CreateTemp("", "hangar-post-*")
	if err != nil {
		return nil, fmt.Errorf("create form file: %w", err)
	}

	file := &postFile{Reader: spooled, spooled: spooled}
	if file.size, err = io.Copy(spooled, io.MultiReader(&head, src)); err != nil {
		return nil, errors.Join(fmt.Errorf("store form file: %w", err), file.Close())
	}
	if _, err := spooled.Seek(0, io.SeekStart); err != nil {
		return nil, errors.Join(fmt.Errorf("rewind form file: %w", err), file.Close())
	}
	return file, nil
}

func (f *postFile) Close() error {
	if f.spooled == nil {
		return nil
	}
	return errors.Join(f.spooled.Close(), os.Remove(f.spooled.Name()))
}
