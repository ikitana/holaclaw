package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// fakeRelease is a release of a fake GitHub; no notes means no file.
type fakeRelease struct{ tag, notes string }

// fakeReleases serves releases as GitHub does: pages of the list, and each
// file at its own URL.
func fakeReleases(t *testing.T, releases ...fakeRelease) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	mux.HandleFunc("GET /releases", func(w http.ResponseWriter, r *http.Request) {
		size, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		out := []map[string]any{}
		for i := (page - 1) * size; i < min(page*size, len(releases)); i++ {
			assets := []map[string]string{{"name": "SHA256SUMS", "browser_download_url": srv.URL + "/unexpected"}}
			if releases[i].notes != "" {
				assets = append(assets, map[string]string{
					"name": "RELEASE_NOTES.md", "browser_download_url": srv.URL + "/notes/" + releases[i].tag,
				})
			}
			out = append(out, map[string]any{"tag_name": releases[i].tag, "assets": assets})
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("GET /notes/{tag}", func(w http.ResponseWriter, r *http.Request) {
		for _, rel := range releases {
			if rel.tag == r.PathValue("tag") {
				_, _ = w.Write([]byte(rel.notes))
			}
		}
	})
	return srv
}

// releaseNotes runs printReleaseNotes against srv; an empty to is the latest.
func releaseNotes(t *testing.T, srv *httptest.Server, from, to string) (string, string, error) {
	t.Helper()
	parse := func(s string) releaseVersion {
		v, ok := parseVersion(s)
		if !ok {
			t.Fatalf("%q is not a version", s)
		}
		return v
	}
	var end *releaseVersion
	if to != "" {
		v := parse(to)
		end = &v
	}
	var out, errOut strings.Builder
	err := printReleaseNotes(context.Background(), &cli{stdout: &out, stderr: &errOut}, srv.URL+"/releases", parse(from), end)
	return out.String(), errOut.String(), err
}

func TestReleaseNotes(t *testing.T) {
	// In the order of publication, which is not the order of the versions:
	// v1.2.1 is a patch published after v1.10.0.
	srv := fakeReleases(t,
		fakeRelease{"v1.11.0-rc2", "#### Gizmos\n\nTry rc2.\n"},
		fakeRelease{"v1.11.0-rc1", "#### Gizmos\n\nTry rc1.\n"},
		fakeRelease{"v1.2.1", "#### Patch\n\nMended.\n"},
		fakeRelease{"v1.10.0", "#### Widgets\n\nTry \x1b[31mwidget add\x1b[0m.\n"},
		fakeRelease{"v1.10.0-rc1", "#### Widgets\n\nTry it early.\n"},
		fakeRelease{"nightly", "#### Nightly\n"},
		fakeRelease{"v1.3.0", ""},
		fakeRelease{"v1.2.0", "#### Gadgets\n\nTry gadget add.\n"},
		fakeRelease{"v1.1.0", ""},
		fakeRelease{"v1.0.0", ""},
	)
	const (
		v1_10 = "## v1.10.0\n\n#### Widgets\n\nTry widget add.\n"
		v1_21 = "## v1.2.1\n\n#### Patch\n\nMended.\n"
		v1_2  = "## v1.2.0\n\n#### Gadgets\n\nTry gadget add.\n"
	)
	for _, c := range []struct{ name, from, to, out, errOut string }{
		{"up to the latest release", "v1.1.0", "", v1_10 + "\n" + v1_21 + "\n" + v1_2, ""},
		{"from is left out, to is not", "v1.2.0", "v1.10.0", v1_10 + "\n" + v1_21, ""},
		{"without the v", "1.1.0", "1.2.0", v1_2, ""},
		{"from a pre-release to its release", "v1.10.0-rc1", "v1.10.0", v1_10, ""},
		{"to a pre-release", "v1.10.0", "v1.11.0-rc1", "## v1.11.0-rc1\n\n#### Gizmos\n\nTry rc1.\n", ""},
		{"between pre-releases", "v1.11.0-rc1", "v1.11.0-rc2", "## v1.11.0-rc2\n\n#### Gizmos\n\nTry rc2.\n", ""},
		{"releases without notes", "v1.0.0", "v1.1.0", "", "no release notes between v1.0.0 and v1.1.0\n"},
		{"the same release", "v1.2.0", "v1.2.0", "", "no release notes between v1.2.0 and v1.2.0\n"},
		{"already on the latest", "v1.10.0", "", "", "no release is newer than v1.10.0\n"},
		{"ahead of the latest", "v1.11.0-rc1", "", "", "no release is newer than v1.11.0-rc1\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, errOut, err := releaseNotes(t, srv, c.from, c.to)
			if err != nil || out != c.out || errOut != c.errOut {
				t.Errorf("err = %v\nstdout = %q\n  want = %q\nstderr = %q\n  want = %q", err, out, c.out, errOut, c.errOut)
			}
		})
	}
	for _, c := range []struct{ from, to, says string }{
		{"v1.1.5", "v1.2.0", "there is no release v1.1.5"},
		{"v1.1.0", "v1.9.0", "there is no release v1.9.0"},
	} {
		if out, _, err := releaseNotes(t, srv, c.from, c.to); err == nil || err.Error() != c.says || out != "" {
			t.Errorf("%s to %s: err = %v, stdout = %q, want %q", c.from, c.to, err, out, c.says)
		}
	}
}

// The list comes in pages, and the release to start from may be on the last.
func TestReleaseNotesPages(t *testing.T) {
	var releases []fakeRelease
	for i := 2*releasesPerPage - 1; i >= 0; i-- {
		releases = append(releases, fakeRelease{tag: fmt.Sprintf("v1.%d.0", i)})
	}
	releases[len(releases)-2].notes = "#### Early\n"
	out, _, err := releaseNotes(t, fakeReleases(t, releases...), "v1.0.0", "")
	if want := "## v1.1.0\n\n#### Early\n"; err != nil || out != want {
		t.Errorf("err = %v, stdout = %q, want %q", err, out, want)
	}
}

func TestReleaseNotesFailures(t *testing.T) {
	const list = `[{"tag_name":"v1.2.0","assets":[{"name":"RELEASE_NOTES.md","browser_download_url":"http://%[1]s/v1.2.0"}]},
		{"tag_name":"v1.1.0","assets":[{"name":"RELEASE_NOTES.md","browser_download_url":"http://%[1]s/v1.1.0"}]},
		{"tag_name":"v1.0.0"}]`
	for _, c := range []struct {
		name  string
		serve http.HandlerFunc
		says  string
	}{
		{"the list fails", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) },
			"502 Bad Gateway"},
		{"rate limited", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(http.StatusForbidden)
		}, "hourly limit"},
		{"not JSON", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) },
			"list the releases: invalid character"},
		{"one file fails", func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/releases":
				_, _ = fmt.Fprintf(w, list, r.Host)
			case "/v1.2.0":
				_, _ = w.Write([]byte("#### Printed only when all are read\n"))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}, "release notes of v1.1.0: "},
		{"a file is too large", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/releases" {
				_, _ = fmt.Fprintf(w, list, r.Host)
				return
			}
			_, _ = w.Write(make([]byte, maxReleaseNotes+1))
		}, "more than"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(c.serve)
			defer srv.Close()
			out, _, err := releaseNotes(t, srv, "v1.0.0", "")
			if err == nil || !strings.Contains(err.Error(), c.says) || out != "" {
				t.Errorf("err = %v, stdout = %q, want %q and nothing printed", err, out, c.says)
			}
		})
	}
}

// These fail before anything is downloaded.
func TestReleaseNotesUsage(t *testing.T) {
	for _, c := range []struct {
		args []string
		says string
	}{
		{[]string{"release-notes"}, "this build (dev) is not a release"},
		{[]string{"release-notes", "latest"}, `"latest" is not a version`},
		{[]string{"release-notes", "v1.2"}, `"v1.2" is not a version`},
		{[]string{"release-notes", "v1.2.0", "next"}, `"next" is not a version`},
		{[]string{"release-notes", "v1.10.0", "v1.9.0"}, "v1.9.0 is older than v1.10.0"},
		{[]string{"release-notes", "v1.2.0", "v1.2.0-rc1"}, "v1.2.0-rc1 is older than v1.2.0"},
		{[]string{"release-notes", "a", "b", "c"}, "accepts at most 2 arg(s), received 3"},
	} {
		code, out, errOut := runCLI(t, "", c.args...)
		if code != 2 || out != "" || !strings.Contains(errOut, c.says) || !strings.Contains(errOut, "usage: holaclaw release-notes") {
			t.Errorf("%v: exit = %d, stdout = %q, stderr = %q, want %q", c.args, code, out, errOut, c.says)
		}
	}
}
