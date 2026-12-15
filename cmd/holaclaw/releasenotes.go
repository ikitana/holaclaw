package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"holaclaw/internal/daemon"
)

const (
	// releasesURL lists the published releases, newest first, with no token.
	releasesURL = "https://api.github.com/repos/ikitana/holaclaw/releases"
	// releaseNotesFile is the file a release with release notes carries
	// (RELEASING.md). One without it has nothing to say.
	releaseNotesFile = "RELEASE_NOTES.md"

	releasesPerPage     = 100
	releaseNotesTimeout = 30 * time.Second
	// maxReleasesPage and maxReleaseNotes bound what is read of a response.
	maxReleasesPage = 16 << 20
	maxReleaseNotes = 1 << 20
)

func newReleaseNotesCmd(c *cli) *cobra.Command {
	return &cobra.Command{
		Use:   "release-notes [from] [to]",
		Short: "what changed between two releases",
		Long: `Print the release notes of every release after <from>, up to and including
<to>, newest first. <from> is the version of this binary unless given, and
<to> the latest release. The notes are downloaded from GitHub.`,
		Args: cobra.MaximumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			from, to := daemon.Version, ""
			if len(args) > 0 {
				from = args[0]
			}
			if len(args) > 1 {
				to = args[1]
			}
			start, ok := parseVersion(from)
			switch {
			case !ok && len(args) == 0:
				return usagef(cmd, "this build (%s) is not a release: give the version to start from", from)
			case !ok:
				return usagef(cmd, "%q is not a version of the form v1.2.3", from)
			}
			var end *releaseVersion
			if to != "" {
				v, ok := parseVersion(to)
				if !ok {
					return usagef(cmd, "%q is not a version of the form v1.2.3", to)
				}
				if v.compare(start) < 0 {
					return usagef(cmd, "%s is older than %s: give the older version first", v.tag, start.tag)
				}
				end = &v
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), releaseNotesTimeout)
			defer cancel()
			if err := printReleaseNotes(ctx, c, releasesURL, start, end); err != nil {
				return interrupted(cmd.Context(), err)
			}
			return nil
		},
	}
}

// releaseVersion is a parsed release tag, vX.Y.Z or vX.Y.Z-suffix.
type releaseVersion struct {
	tag  string
	core [3]int
	pre  string
}

var versionForm = regexp.MustCompile(`^v?(\d{1,9})\.(\d{1,9})\.(\d{1,9})(-[0-9A-Za-z.-]+)?$`)

// parseVersion reads a version with or without its v.
func parseVersion(s string) (releaseVersion, bool) {
	m := versionForm.FindStringSubmatch(s)
	if m == nil {
		return releaseVersion{}, false
	}
	v := releaseVersion{tag: "v" + strings.TrimPrefix(s, "v"), pre: m[4]}
	for i := range v.core {
		v.core[i], _ = strconv.Atoi(m[i+1]) // at most nine digits
	}
	return v, true
}

// compare orders versions, a pre-release before its release. Two
// pre-releases of one release are equal: nothing here needs their order.
func (v releaseVersion) compare(o releaseVersion) int {
	if n := slices.Compare(v.core[:], o.core[:]); n != 0 {
		return n
	}
	switch {
	case v.pre != "" && o.pre == "":
		return -1
	case v.pre == "" && o.pre != "":
		return 1
	}
	return 0
}

// release is what the command reads of a release on GitHub.
type release struct {
	Tag    string `json:"tag_name"`
	Assets []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`

	version releaseVersion
}

// printReleaseNotes prints the notes of the releases after from, up to and
// including to, or the latest release when to is nil. A pre-release is left
// out unless it is to: its notes come again in the release it leads to.
func printReleaseNotes(ctx context.Context, c *cli, url string, from releaseVersion, to *releaseVersion) error {
	releases, err := listReleases(ctx, url)
	if err != nil {
		return err
	}
	if to == nil {
		i := slices.IndexFunc(releases, func(r release) bool { return r.version.pre == "" })
		if i < 0 || releases[i].version.compare(from) <= 0 {
			_, _ = fmt.Fprintf(c.stderr, "no release is newer than %s\n", from.tag)
			return nil
		}
		to = &releases[i].version
	}
	// A version that was never released is a typo, which would otherwise
	// print the notes of some other range.
	for _, v := range []releaseVersion{from, *to} {
		if !slices.ContainsFunc(releases, func(r release) bool { return r.version.tag == v.tag }) {
			return fmt.Errorf("there is no release %s", v.tag)
		}
	}

	// Everything is downloaded before anything is printed, so a failure
	// never leaves a part that looks like the whole.
	var out strings.Builder
	for _, r := range releases {
		if r.version.tag == from.tag {
			continue
		}
		between := r.version.pre == "" && r.version.compare(from) > 0 && r.version.compare(*to) < 0
		if !between && r.version.tag != to.tag {
			continue
		}
		for _, a := range r.Assets {
			if a.Name != releaseNotesFile {
				continue
			}
			text, err := download(ctx, a.URL, maxReleaseNotes)
			if err != nil {
				return fmt.Errorf("release notes of %s: %w", r.version.tag, err)
			}
			if out.Len() > 0 {
				out.WriteString("\n")
			}
			fmt.Fprintf(&out, "## %s\n\n", r.version.tag)
			for line := range strings.Lines(strings.TrimSpace(string(text))) {
				out.WriteString(printable(line) + "\n")
			}
		}
	}
	if out.Len() == 0 {
		_, _ = fmt.Fprintf(c.stderr, "no release notes between %s and %s\n", from.tag, to.tag)
		return nil
	}
	_, err = io.WriteString(c.stdout, out.String())
	return err
}

// listReleases reads every published release, newest version first. A tag
// that is not a version is left out.
func listReleases(ctx context.Context, url string) ([]release, error) {
	var all []release
	for page := 1; ; page++ {
		body, err := download(ctx, fmt.Sprintf("%s?per_page=%d&page=%d", url, releasesPerPage, page), maxReleasesPage)
		if err != nil {
			return nil, fmt.Errorf("list the releases: %w", err)
		}
		var rs []release
		if err := json.Unmarshal(body, &rs); err != nil {
			return nil, fmt.Errorf("list the releases: %w", err)
		}
		for _, r := range rs {
			if v, ok := parseVersion(r.Tag); ok {
				r.version = v
				all = append(all, r)
			}
		}
		if len(rs) < releasesPerPage {
			break
		}
	}
	slices.SortStableFunc(all, func(a, b release) int { return b.version.compare(a.version) })
	return all, nil
}

// download reads url, which must answer 200 with at most limit bytes.
func download(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		// Without a token GitHub allows a number of calls an hour per address.
		if resp.Header.Get("X-RateLimit-Remaining") == "0" {
			return nil, fmt.Errorf("GitHub's hourly limit for this address is used up: try again later")
		}
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("GET %s: more than %d bytes", url, limit)
	}
	return body, nil
}
