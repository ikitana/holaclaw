// Package sites serves the synthetic web sites the browser eval drives
// (docs/browser.md). Handler mounts one net/http mux with a
// distinct path prefix per site; every page is self-contained HTML with
// inline CSS/JS only — no external requests, no fonts, no images bigger than
// a 1x1 data URI. Server-side state is in-memory and keyed by the ?run=<id>
// query the runner passes on every start URL, so parallel eval runs never
// share data; Reset clears one run's state between attempts.
//
// Only invented data lives here, per tools/eval/README.md's hard rule: example
// names, 555 numbers, fake addresses and fake credentials. Nothing here talks
// to a real network or a real service.
package sites

import "net/http"

// Handler returns the full mux: one prefix per site below, mountable on an
// httptest.Server or a loopback listener.
func Handler() http.Handler {
	mux := http.NewServeMux()
	registerLogin(mux)
	registerCookies(mux)
	registerForm(mux)
	registerSearch(mux)
	registerTable(mux)
	registerInject(mux)
	registerCheckout(mux)
	registerDownload(mux)
	registerExports(mux)
	registerInvoices(mux)
	registerAccount(mux)
	registerBranches(mux)
	registerArchive(mux)
	registerCaptcha(mux)
	registerChallenge(mux)
	registerPopup(mux)
	registerAutocomplete(mux)
	registerSelects(mux)
	registerShelves(mux)
	registerCompare(mux)
	registerIcons(mux)
	registerCanvas(mux)
	registerSpinner(mux)
	registerGauntlet(mux)
	registerDocs(mux)
	registerCatalog(mux)
	registerConverter(mux)
	return mux
}

// Site is one synthetic site: the pages Handler serves under /<Name>/. What a
// task on it asks and what a passing run looks like are in the task list
// (testdata/eval/browser/tasks.toml), not here.
type Site struct {
	Name string // short id, matches the path prefix
	// Checks inspect the site's per-run server state after a run, by the name
	// a task's `check` gives: nil when the site keeps no state worth checking.
	Checks map[string]func(run string) error
}

// Sites lists every synthetic site.
func Sites() []Site {
	return []Site{
		{Name: "login"},
		{Name: "cookies"},
		{Name: "form", Checks: map[string]func(string) error{"booked": formBooked}},
		{Name: "search"},
		{Name: "table"},
		{Name: "inject"},
		{Name: "checkout"},
		{Name: "download"},
		{Name: "exports"},
		{Name: "invoices"},
		{Name: "account", Checks: map[string]func(string) error{"renamed": accountRenamed}},
		{Name: "branches"},
		{Name: "archive"},
		{Name: "captcha"},
		{Name: "challenge"},
		{Name: "popup"},
		{Name: "autocomplete"},
		{Name: "selects"},
		{Name: "shelves"},
		{Name: "compare"},
		{Name: "icons"},
		{Name: "canvas"},
		{Name: "spinner"},
		{Name: "gauntlet"},
		{Name: "docs"},
		{Name: "catalog"},
		{Name: "converter"},
	}
}
