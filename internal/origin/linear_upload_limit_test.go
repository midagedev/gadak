package origin

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/midagedev/gadak/internal/httppolicy"
	"github.com/midagedev/gadak/internal/linear"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The storage PUT carries the whole file, so the limit of an API call must
// not end it.
func TestLinearUploadHasTheTimeOfAnUpload(t *testing.T) {
	var left time.Duration
	c := linear.New("test-key")
	c.Retries = 1
	c.HTTP = &http.Client{Timeout: time.Minute, Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.Method == http.MethodPut:
			end, _ := r.Context().Deadline()
			left = time.Until(end)
		case strings.Contains(string(body), "fileUpload"):
			_, _ = w.WriteString(`{"data":{"fileUpload":{"success":true,"uploadFile":{"uploadUrl":"https://storage.example/a","assetUrl":"https://uploads.example/a","headers":[]}}}}`)
		case strings.Contains(string(body), "attachmentCreate"):
			_, _ = w.WriteString(`{"data":{"attachmentCreate":{"success":true,"attachment":{"id":"at1","title":"a.txt","url":"https://uploads.example/a"}}}}`)
		default:
			_, _ = w.WriteString(`{"data":{"issue":{"id":"i1","identifier":"FIX-1","team":{"id":"t1","key":"FIX"}}}}`)
		}
		return w.Result(), nil
	})}
	if _, err := (&linearWriter{c: c}).Upload(context.Background(), "FIX-1", "a.txt", strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	if left < httppolicy.UploadTimeout/2 {
		t.Errorf("the upload had %s, want about %s", left, httppolicy.UploadTimeout)
	}
}
