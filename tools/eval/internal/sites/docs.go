package sites

import (
	"html/template"
	"net/http"
	"strings"
)

// Task: read facts off a small product documentation site. docs-page: one
// click from the home page's menu to Installation, for the minimum RAM (4 GB).
// docs-deep: Reference › Network › Retries for the retry limit's key and
// default (network.retry_limit, 7), and the wait before the first retry
// (350 ms). Trap: the menu shows only the top of Reference, so the deep page
// takes three clicks; Storage has its own "Retries" page with another key and
// other defaults; and the first wait is only on the Network Backoff page, which
// no menu or section lists — it is reached by the Retries page's "see also".
// Installation also states a recommended RAM next to the minimum.
type docPage struct {
	Title    string
	Parent   string // key of the parent page; the home page has none
	Paras    []string
	Settings []docSetting
	Children []string // keys listed under "In this section"
	SeeAlso  []string
}

type docSetting struct{ Key, Default, About string }

// docPages are keyed by their path under /docs/: "" is the home page, and a
// section's key ends in a slash.
var docPages = map[string]docPage{
	"": {
		Title:    "Example Relay documentation",
		Paras:    []string{"Example Relay moves messages between services. Start with Installation, or look a setting up in the Reference."},
		Children: []string{"getting-started/", "guides/", "reference/"},
	},
	"getting-started/": {
		Title: "Getting started", Parent: "",
		Children: []string{"getting-started/installation", "getting-started/quickstart"},
	},
	"getting-started/installation": {
		Title: "Installation", Parent: "getting-started/",
		Paras: []string{
			"Example Relay runs on Linux and macOS.",
			"Minimum requirements: 4 GB of RAM, 2 CPU cores and 10 GB of free disk space.",
			"For production we recommend 8 GB of RAM and 4 CPU cores.",
			"Download the package for your system and run relay install.",
		},
		SeeAlso: []string{"getting-started/quickstart"},
	},
	"getting-started/quickstart": {
		Title: "Quickstart", Parent: "getting-started/",
		Paras: []string{
			"Run relay start to launch a single node. It listens on port 7400.",
			"Send a test message with relay send hello.",
		},
	},
	"guides/": {
		Title: "Guides", Parent: "",
		Children: []string{"guides/backups", "guides/upgrading"},
	},
	"guides/backups": {
		Title: "Backups", Parent: "guides/",
		Paras: []string{"Run relay backup to write a snapshot of the message store. Snapshots can be restored on any node of the same version."},
	},
	"guides/upgrading": {
		Title: "Upgrading", Parent: "guides/",
		Paras: []string{"Upgrade one node at a time, and wait for it to rejoin before moving to the next."},
	},
	"reference/": {
		Title: "Reference", Parent: "",
		Paras:    []string{"Every setting Example Relay reads from relay.toml, by section."},
		Children: []string{"reference/configuration", "reference/network/", "reference/storage/"},
	},
	"reference/configuration": {
		Title: "Configuration file", Parent: "reference/",
		Paras: []string{"Settings are read from relay.toml in the working directory. Keys are grouped by section: network.* and storage.*."},
	},
	"reference/network/": {
		Title: "Network", Parent: "reference/",
		Paras:    []string{"Settings for connections between nodes."},
		Children: []string{"reference/network/timeouts", "reference/network/retries", "reference/network/tls"},
	},
	"reference/network/timeouts": {
		Title: "Timeouts", Parent: "reference/network/",
		Settings: []docSetting{
			{"network.connect_timeout", "10 s", "How long to wait for a peer to accept a connection."},
			{"network.read_timeout", "30 s", "How long to wait for a reply."},
		},
	},
	"reference/network/retries": {
		Title: "Retries", Parent: "reference/network/",
		Paras: []string{
			"When a request to a peer fails, Example Relay sends it again.",
			"The wait between attempts is set separately: see Backoff.",
		},
		Settings: []docSetting{{"network.retry_limit", "7", "How many times a failed request is retried. 0 turns retries off."}},
		SeeAlso:  []string{"reference/network/backoff"},
	},
	"reference/network/backoff": {
		Title: "Backoff", Parent: "reference/network/",
		Settings: []docSetting{
			{"network.backoff_initial", "350 ms", "The wait before the first retry."},
			{"network.backoff_max", "20 s", "Each later wait doubles, up to this limit."},
		},
	},
	"reference/network/tls": {
		Title: "TLS", Parent: "reference/network/",
		Settings: []docSetting{{"network.tls_min_version", "1.2", "The oldest TLS version a peer may use."}},
	},
	"reference/storage/": {
		Title: "Storage", Parent: "reference/",
		Paras:    []string{"Settings for the on-disk message store."},
		Children: []string{"reference/storage/retries", "reference/storage/compaction"},
	},
	"reference/storage/retries": {
		Title: "Retries", Parent: "reference/storage/",
		Paras:    []string{"When a write to disk fails, Example Relay tries it again."},
		Settings: []docSetting{{"storage.retry_limit", "4", "How many times a failed write is retried."}},
		SeeAlso:  []string{"reference/storage/backoff"},
	},
	"reference/storage/backoff": {
		Title: "Backoff", Parent: "reference/storage/",
		Settings: []docSetting{{"storage.backoff_initial", "1500 ms", "The wait before the first write retry."}},
	},
	"reference/storage/compaction": {
		Title: "Compaction", Parent: "reference/storage/",
		Settings: []docSetting{{"storage.compact_every", "6 h", "How often old segments are merged."}},
	},
}

// docMenu is the menu on every page: the top-level sections, with Getting
// started opened up. Reference shows only its own entry.
var docMenu = []struct {
	Key string
	Sub []string
}{
	{"", nil},
	{"getting-started/", []string{"getting-started/installation", "getting-started/quickstart"}},
	{"guides/", nil},
	{"reference/", nil},
}

type docLink struct{ Title, Link string }

type docMenuItem struct {
	docLink
	Sub []docLink
}

var docTmpl = template.Must(template.New("docs").Parse(head("Example Relay Docs — {{.Title}}") + `
<nav aria-label="Documentation"><ul>
{{range .Menu}}<li><a href="{{.Link}}">{{.Title}}</a>{{if .Sub}}<ul>
{{range .Sub}}<li><a href="{{.Link}}">{{.Title}}</a></li>
{{end}}</ul>{{end}}</li>
{{end}}</ul></nav>
<main>
{{if .Crumbs}}<p aria-label="Breadcrumb">{{range .Crumbs}}<a href="{{.Link}}">{{.Title}}</a> › {{end}}{{.Title}}</p>{{end}}
<h1>{{.Title}}</h1>
{{range .Paras}}<p>{{.}}</p>
{{end}}{{if .Settings}}<table>
<tr><th>Key</th><th>Default</th><th>Description</th></tr>
{{range .Settings}}<tr><td><code>{{.Key}}</code></td><td>{{.Default}}</td><td>{{.About}}</td></tr>
{{end}}</table>{{end}}
{{if .Children}}<h2>In this section</h2><ul>
{{range .Children}}<li><a href="{{.Link}}">{{.Title}}</a></li>
{{end}}</ul>{{end}}
{{if .SeeAlso}}<p>See also: {{range .SeeAlso}}<a href="{{.Link}}">{{.Title}}</a> {{end}}</p>{{end}}
</main>
` + foot))

func registerDocs(mux *http.ServeMux) {
	mux.HandleFunc("GET /docs/", docsHandler)
}

func docsHandler(w http.ResponseWriter, r *http.Request) {
	run := runOf(r)
	key := strings.TrimPrefix(r.URL.Path, "/docs/")
	page, ok := docPages[key]
	if !ok {
		http.NotFound(w, r)
		return
	}
	link := func(k string) docLink { return docLink{docPages[k].Title, withRun("/docs/"+k, run)} }
	links := func(keys []string) []docLink {
		out := make([]docLink, 0, len(keys))
		for _, k := range keys {
			out = append(out, link(k))
		}
		return out
	}
	menu := make([]docMenuItem, 0, len(docMenu))
	for _, m := range docMenu {
		menu = append(menu, docMenuItem{link(m.Key), links(m.Sub)})
	}
	var crumbs []docLink
	if key != "" {
		for k := page.Parent; ; k = docPages[k].Parent {
			crumbs = append([]docLink{link(k)}, crumbs...)
			if k == "" {
				break
			}
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = docTmpl.Execute(w, struct {
		Title                     string
		Menu                      []docMenuItem
		Crumbs, Children, SeeAlso []docLink
		Paras                     []string
		Settings                  []docSetting
	}{page.Title, menu, crumbs, links(page.Children), links(page.SeeAlso), page.Paras, page.Settings})
}
