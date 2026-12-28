// Package responsefiles implements the bounded MP4 subset of the Files API.
package responsefiles

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

const Model = "gpt-6.3-astra"
const maxFileSize = 32 << 20
const MaxRequestSize = maxFileSize + (1 << 20)
const defaultLifetime = 24 * time.Hour

var validID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func ValidID(id string) bool { return validID.MatchString(id) }

func Digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// Upload keeps large parts in multipart's temporary storage. Close it after
// forwarding even if building the upstream request fails.
type Upload struct {
	openBody    func() io.ReadCloser
	lifetime    time.Duration
	ContentType string
	Length      int64
	file        multipart.File
	form        *multipart.Form
}

func (u *Upload) Close() {
	if u.file != nil {
		_ = u.file.Close()
	}
	if u.form != nil {
		_ = u.form.RemoveAll()
	}
}

var ErrTooLarge = errors.New("MP4 exceeds 32 MiB")
var ErrInvalidUpload = errors.New("expected one video/mp4 file and purpose=user_data")

func ParseUpload(w http.ResponseWriter, r *http.Request) (*Upload, error) {
	if r.ContentLength > MaxRequestSize {
		return nil, ErrTooLarge
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxRequestSize)
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, ErrInvalidUpload
	}
	form, err := reader.ReadForm(2 << 20)
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) || errors.Is(err, multipart.ErrMessageTooLarge) {
			return nil, ErrTooLarge
		}
		return nil, ErrInvalidUpload
	}
	u := &Upload{form: form}
	if err := u.prepare(); err != nil {
		u.Close()
		return nil, err
	}
	return u, nil
}

func (u *Upload) prepare() error {
	vals := u.form.Value
	if len(u.form.File) != 1 || len(u.form.File["file"]) != 1 || len(vals["purpose"]) != 1 || vals["purpose"][0] != "user_data" {
		return ErrInvalidUpload
	}
	seconds := int(defaultLifetime / time.Second)
	if len(vals) != 1 {
		anchor, ttl := vals["expires_after[anchor]"], vals["expires_after[seconds]"]
		if len(vals) != 3 || len(anchor) != 1 || anchor[0] != "created_at" || len(ttl) != 1 {
			return ErrInvalidUpload
		}
		n, err := strconv.Atoi(ttl[0])
		if err != nil || n < 3600 || n > 2592000 {
			return errors.New("expires_after must be between 3600 and 2592000 seconds")
		}
		seconds = n
	}
	fh := u.form.File["file"][0]
	if fh.Size > maxFileSize {
		return ErrTooLarge
	}
	mediaType, _, err := mime.ParseMediaType(fh.Header.Get("Content-Type"))
	if err != nil || mediaType != "video/mp4" || fh.Size == 0 || strings.ContainsAny(fh.Filename, "\r\n\x00") {
		return ErrInvalidUpload
	}
	u.file, err = fh.Open()
	if err != nil {
		return ErrInvalidUpload
	}
	var magic [12]byte
	if _, err = u.file.ReadAt(magic[:], 0); err != nil || string(magic[4:8]) != "ftyp" {
		return ErrInvalidUpload
	}

	// Rebuild only the framing. Never copy arbitrary client part headers or fields.
	var header bytes.Buffer
	writer := multipart.NewWriter(&header)
	if err = writer.WriteField("purpose", "user_data"); err != nil {
		return err
	}
	if err = writer.WriteField("expires_after[anchor]", "created_at"); err != nil {
		return err
	}
	if err = writer.WriteField("expires_after[seconds]", strconv.Itoa(seconds)); err != nil {
		return err
	}
	part := textproto.MIMEHeader{}
	part.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": "file", "filename": "clip.mp4"}))
	part.Set("Content-Type", "video/mp4")
	if _, err = writer.CreatePart(part); err != nil {
		return err
	}
	start := header.Len()
	if err = writer.Close(); err != nil {
		return err
	}
	u.lifetime = time.Duration(seconds) * time.Second
	u.openBody = func() io.ReadCloser {
		return io.NopCloser(io.MultiReader(bytes.NewReader(header.Bytes()[:start]), io.NewSectionReader(u.file, 0, fh.Size), bytes.NewReader(header.Bytes()[start:])))
	}
	u.Length = int64(header.Len()) + fh.Size
	u.ContentType = writer.FormDataContentType()
	return nil
}

// A Route identifies the upstream project, including the configured credential.
// Only its digest and a file ID digest need to be persisted.
func Route(url string, h http.Header) string {
	return Digest(strings.Join([]string{url, h.Get("Authorization"), h.Get("OpenAI-Organization"), h.Get("OpenAI-Project")}, "\x00"))
}

type Client struct {
	Prepare func(*http.Request) error
	HTTP    *http.Client
	URL     string
	Header  http.Header
}

type Result struct {
	ID        string
	Body      []byte
	ExpiresAt int64
}

type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

func NotFound() *Error {
	return &Error{http.StatusNotFound, "file_not_found", "Video file not found or expired"}
}

func Unavailable() *Error {
	return &Error{http.StatusServiceUnavailable, "file_route_unavailable", "No available Responses API project for this video file"}
}

func Invalid(message string) *Error {
	return &Error{http.StatusBadRequest, "invalid_request_error", message}
}

func (c Client) Do(ctx context.Context, u *Upload, id string) (Result, *Error) {
	method, url := http.MethodPost, c.URL
	var body io.Reader
	if u == nil {
		if !ValidID(id) {
			return Result{}, NotFound()
		}
		method, url = http.MethodDelete, c.URL+"/"+id
	} else {
		body = u.openBody()
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil || c.HTTP == nil {
		return Result{}, Unavailable()
	}
	req.Header = c.Header.Clone()
	req.Header.Set("Accept", "application/json")
	if u != nil {
		req.ContentLength = u.Length
		req.GetBody = func() (io.ReadCloser, error) { return u.openBody(), nil }
		req.Header.Set("Content-Type", u.ContentType)
	}
	if c.Prepare != nil {
		if err := c.Prepare(req); err != nil {
			return Result{}, Unavailable()
		}
	}
	client := *c.HTTP
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	failure := &Error{http.StatusBadGateway, "file_upstream_error", "Files API returned an invalid response"}
	res, err := client.Do(req)
	if err != nil {
		return Result{}, &Error{http.StatusBadGateway, "file_upstream_error", "Files API request failed"}
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		if res.StatusCode == http.StatusNotFound && u == nil {
			return Result{}, NotFound()
		}
		switch res.StatusCode {
		case http.StatusRequestEntityTooLarge, http.StatusTooManyRequests, http.StatusBadRequest, http.StatusUnsupportedMediaType, http.StatusServiceUnavailable:
			failure.Status = res.StatusCode
		}
		failure.Message = fmt.Sprintf("Upstream Files API returned HTTP %d", res.StatusCode)
		return Result{}, failure
	}
	const maxResponse = 256 << 10
	raw, e := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if e != nil || len(raw) > maxResponse || !gjson.ValidBytes(raw) {
		return Result{}, failure
	}
	data := gjson.ParseBytes(raw)
	fid := data.Get("id").Str
	if !ValidID(fid) || !data.IsObject() || data.Get("error").IsObject() {
		return Result{}, failure
	}
	if u == nil && (fid != id || data.Get("deleted").Type != gjson.True) {
		return Result{}, failure
	}
	expiresAt := data.Get("expires_at").Int()
	if u != nil && expiresAt <= 0 {
		// Compatible APIs sometimes return only id. Do not retain an unbounded
		// local binding when the requested expiration is absent in the receipt.
		expiresAt = time.Now().Add(u.lifetime).Unix()
	}
	return Result{ID: fid, Body: raw, ExpiresAt: expiresAt}, nil
}
