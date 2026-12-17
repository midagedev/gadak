package main

// gadak doctor --bundle — one file to attach to a bug report (GDK-2037).
//
// It holds the doctor document and the log, never the mirror, the tracker's
// record or config.json, and it sends nothing: it writes a file and prints
// where. The log was already stripped of credentials when it was written, but
// it is read by the person whose machine it is; a bundle goes to a public
// issue, so it is masked a second time here.

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/midagedev/gadak/internal/applog"
	"github.com/midagedev/gadak/internal/config"
)

var (
	bundleEmailRe = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	bundleKeyRe   = regexp.MustCompile(`\b[A-Z][A-Z0-9_]+-[0-9]+\b`)
)

// bundleNotKeys are the standards that look like an issue key.
var bundleNotKeys = map[string]bool{"UTF": true, "SHA": true, "RFC": true, "ISO": true, "HTTP": true}

// maskForReport is the second pass. Hosts and addresses stay on purpose: a
// wrong one is the cause of most connection reports, and hiding it makes the
// bundle useless. The MANIFEST says so.
func maskForReport(s, home string) string {
	s = string(applog.Scrub([]byte(s)))
	s = bundleEmailRe.ReplaceAllString(s, "<email>")
	if home != "" {
		s = strings.ReplaceAll(s, home, "~")
		// Windows paths reach JSON and %q output with doubled separators.
		s = strings.ReplaceAll(s, strings.ReplaceAll(home, `\`, `\\`), "~")
	}
	return bundleKeyRe.ReplaceAllStringFunc(s, func(k string) string {
		if prefix, _, _ := strings.Cut(k, "-"); bundleNotKeys[prefix] {
			return k
		}
		return "<issue>"
	})
}

const bundleManifest = `gadak doctor --bundle, %s

doctor.json    what gadak doctor --json prints
logs/          gadak.log and, when there is one, the file it rotated from

Masked: tokens, email addresses, issue keys, the home directory.
Kept:   host names and IP addresses, workspace names, project and space keys,
        and whatever an error message quoted. Read the files before you
        attach this somewhere public.
Absent: the mirror, the tracker's own record, config.json, issue text.
`

func writeDoctorBundle(dst string, rep doctorReport, now time.Time) (err error) {
	home, _ := os.UserHomeDir()
	doc, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	type member struct{ name, body string }
	members := []member{
		{"MANIFEST.txt", fmt.Sprintf(bundleManifest, now.UTC().Format(time.RFC3339))},
		{"doctor.json", maskForReport(string(doc), home) + "\n"},
	}
	dir, err := config.DirFor("")
	if err != nil {
		return err
	}
	log := applog.Path(dir)
	for _, p := range []string{log, log + ".1"} {
		b, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		members = append(members, member{path.Join("logs", filepath.Base(p)), maskForReport(string(b), home)})
	}

	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(dst)
		}
	}()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, m := range members {
		if err := tw.WriteHeader(&tar.Header{Name: m.name, Mode: 0o600, Size: int64(len(m.body)), ModTime: now}); err != nil {
			return err
		}
		if _, err := tw.Write([]byte(m.body)); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}
