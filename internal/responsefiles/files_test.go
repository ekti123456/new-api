package responsefiles

import (
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMP4MultipartBounds(t *testing.T) {
	// ReadForm should spill large videos to disk and clean up on rejection too.
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	for _, tc := range []struct {
		name, purpose, mime, seconds string
		size                         int
		ok                           bool
	}{
		{"limit", "user_data", "video/mp4", "3600", maxFileSize, true},
		{"over", "user_data", "video/mp4", "3600", maxFileSize + 1, false},
		{"missing purpose", "", "video/mp4", "", 120, false},
		{"other purpose", "assistants", "video/mp4", "", 120, false},
		{"audio", "user_data", "audio/wav", "", 120, false},
		{"invalid expiration", "user_data", "video/mp4", "3599", 120, false},
		{"empty", "user_data", "video/mp4", "", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr, pw := io.Pipe()
			defer pr.Close()
			w := multipart.NewWriter(pw)
			contentType := w.FormDataContentType()
			done := make(chan error, 1)
			go func() {
				defer pw.Close()
				if tc.purpose != "" {
					if err := w.WriteField("purpose", tc.purpose); err != nil {
						done <- err
						return
					}
				}
				if tc.seconds != "" {
					if err := w.WriteField("expires_after[anchor]", "created_at"); err != nil {
						done <- err
						return
					}
					if err := w.WriteField("expires_after[seconds]", tc.seconds); err != nil {
						done <- err
						return
					}
				}
				part, err := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="file"; filename="a.mp4"`}, "Content-Type": {tc.mime}})
				if err != nil {
					done <- err
					return
				}
				if tc.size != 0 {
					header := "\x00\x00\x00\x14ftypisom"
					if _, err = io.WriteString(part, header); err != nil {
						done <- err
						return
					}
					buf := make([]byte, 64<<10)
					for left := tc.size - len(header); left > 0; left -= len(buf) {
						if _, err = part.Write(buf[:min(len(buf), left)]); err != nil {
							done <- err
							return
						}
					}
				}
				done <- w.Close()
			}()
			r := httptest.NewRequest("POST", "/v1/files", pr)
			r.Header.Set("Content-Type", contentType)
			u, err := ParseUpload(httptest.NewRecorder(), r)
			require.NoError(t, <-done)
			if tc.ok {
				require.NoError(t, err)
				require.Greater(t, u.Length, int64(tc.size))
				require.LessOrEqual(t, u.Length, int64(MaxRequestSize))
				u.Close()
			} else if tc.size > maxFileSize {
				require.ErrorIs(t, err, ErrTooLarge)
			} else {
				require.Error(t, err)
			}
			entries, readErr := os.ReadDir(dir)
			require.NoError(t, readErr)
			require.Empty(t, entries)
		})
	}
}

func TestFilesCheckUpstreamReceipts(t *testing.T) {
	var redirected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Add(1)
		w.WriteHeader(204)
	}))
	defer target.Close()
	for _, tc := range []struct {
		name, reply string
		status      int
	}{
		{"ok", `{"id":"file-abc","deleted":true}`, 200},
		{"false", `{"id":"file-abc","deleted":false}`, 502},
		{"wrong file", `{"id":"file-other","deleted":true}`, 502},
		{"malformed", "bad", 502},
		{"redirection", "redirect", 502},
		{"missing", "404", 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "DELETE", r.Method)
				assert.Equal(t, "/v1/files/file-abc", r.URL.Path)
				switch tc.reply {
				case "redirect":
					http.Redirect(w, r, target.URL, 307)
				case "404":
					http.Error(w, "nonpublic upstream diagnostics", 404)
				default:
					fmt.Fprint(w, tc.reply)
				}
			}))
			defer from.Close()
			c := Client{URL: from.URL + "/v1/files", HTTP: from.Client(), Header: make(http.Header)}
			got, e := c.Do(t.Context(), nil, "file-abc")
			if tc.status == 200 {
				require.Nil(t, e)
				require.Equal(t, tc.reply, string(got.Body))
			} else {
				require.NotNil(t, e)
				require.Equal(t, tc.status, e.Status)
				require.Empty(t, got.Body)
				require.NotContains(t, e.Message, "nonpublic")
			}
		})
	}
	require.Zero(t, redirected.Load())
}

func TestProtocolFileReferences(t *testing.T) {
	in := []byte(`{"metadata":{"file_id":"ignored"},"input":[
 {"role":"user","content":[{"type":"input_video_reference","execution":"server","file_id":"file-a"}]},
 {"type":"video_read_call","file_id":"file-a","call_id":"c-1"},
 {"type":"video_read_call_output","output":{"frames":[{"timestamp_seconds":0}]}},
 {"type":"function_call","arguments":{"file_id":"ignored"}},
 {"type":"function_call_output","output":"file_id"},
 {"type":"message","content":[{"type":"input_audio","file_id":"file-b"}]}
 ]}`)
	refs, err := References(in)
	require.Nil(t, err)
	require.Equal(t, []Reference{{Digest("file-a"), true}, {Digest("file-b"), false}}, refs)
	refs, err = References(bytes.ReplaceAll(in, []byte("file_id"), []byte(`file\u005fid`)))
	require.Nil(t, err)
	require.Len(t, refs, 2)
	for _, v := range []string{`"execution":"server"`, `"execution":"client","file_id":"file-x"`, `"execution":"server","file_id":"../bad"`, `"execution":"server","file_id":"file-a","file_id":"file-b"`, `"execution":"server","file_id":"` + strings.Repeat("a", 65) + `"`} {
		_, e := References([]byte(`{"input":[{"role":"user","content":[{"type":"input_video_reference",` + v + `}]}]}`))
		require.NotNil(t, e)
		require.Equal(t, 400, e.Status)
	}
}
