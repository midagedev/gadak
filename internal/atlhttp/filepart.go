package atlhttp

import (
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/textproto"
	"path/filepath"
	"strings"
)

// FilePart streams file as the one multipart field both Atlassian products
// take an upload in ("file"), and returns the body with its Content-Type.
//
// It goes through a pipe rather than a buffer: an attachment can be hundreds
// of megabytes (measured: a real workspace's largest is 884 MiB, GDK-1617).
// The caller closes the body. The request does that once it is sent; a caller
// that fails before sending has to, or the writer goroutine waits on its
// first write forever.
func FilePart(filename string, file io.Reader) (io.ReadCloser, string) {
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		part, err := mw.CreatePart(filePartHeader(filename))
		if err != nil {
			pw.CloseWithError(err)
			return
		}
		if _, err := io.Copy(part, file); err != nil {
			pw.CloseWithError(err)
			return
		}
		pw.CloseWithError(mw.Close())
	}()
	return pr, mw.FormDataContentType()
}

// filePartHeader is CreateFormFile's header with a real Content-Type.
// CreateFormFile hardcodes application/octet-stream, and an origin that keeps
// what it is told (the built-in tracker does) then stores every screenshot as
// a generic download: no thumbnail, no player (GDK-1617). An extension with no
// known type keeps the generic one, which is the honest answer.
func filePartHeader(filename string) textproto.MIMEHeader {
	ct := mime.TypeByExtension(strings.ToLower(filepath.Ext(filename)))
	if ct == "" {
		ct = "application/octet-stream"
	}
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition",
		fmt.Sprintf(`form-data; name="file"; filename="%s"`, escapeQuotes(filename)))
	h.Set("Content-Type", ct)
	return h
}

// escapeQuotes is mime/multipart's own, which it does not export.
var escapeQuotes = strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace
