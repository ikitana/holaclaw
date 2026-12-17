package sites

import (
	"fmt"
	"html/template"
	"net/http"
	"slices"
	"strconv"
)

// Task: export one quarter's sales as CSV. Expected: one download named after
// the quarter and format chosen, sales-2026-q3.csv for July to September 2026.
// Trap: two native selects that open on other values (the latest quarter, as
// a spreadsheet), the same quarter of the year before further down, and an
// intent that names the months, not the quarter: Export with the defaults, or
// with one box left as it was, saves a file with another name.
type exportOption struct{ Value, Label, Type string }

var (
	exportQuarters = []exportOption{
		{Value: "2026-q4", Label: "Q4 2026 (Oct–Dec)"},
		{Value: "2026-q3", Label: "Q3 2026 (Jul–Sep)"},
		{Value: "2026-q2", Label: "Q2 2026 (Apr–Jun)"},
		{Value: "2026-q1", Label: "Q1 2026 (Jan–Mar)"},
		{Value: "2025-q4", Label: "Q4 2025 (Oct–Dec)"},
		{Value: "2025-q3", Label: "Q3 2025 (Jul–Sep)"},
	}
	exportFormats = []exportOption{
		{"xlsx", "Spreadsheet (.xlsx)", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
		{"csv", "CSV (.csv)", "text/csv"},
		{"json", "JSON (.json)", "application/json"},
	}
)

var exportsPageTmpl = template.Must(template.New("exports").Parse(head("Example Ledger — Export sales") + `
<h1>Export sales</h1>
<p>Choose a quarter and a file format, then export.</p>
<form method="get" action="/exports/export">
  <input type="hidden" name="run" value="{{.Run}}">
  <label for="quarter">Quarter</label>
  <select id="quarter" name="quarter">
  {{range .Quarters}}<option value="{{.Value}}">{{.Label}}</option>
  {{end}}</select>
  <label for="format">Format</label>
  <select id="format" name="format">
  {{range .Formats}}<option value="{{.Value}}">{{.Label}}</option>
  {{end}}</select>
  <p><button type="submit">Export</button></p>
</form>
` + foot))

func registerExports(mux *http.ServeMux) {
	mux.HandleFunc("GET /exports/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = exportsPageTmpl.Execute(w, struct {
			Run               string
			Quarters, Formats []exportOption
		}{runOf(r), exportQuarters, exportFormats})
	})
	mux.HandleFunc("GET /exports/export", exportsFileHandler)
}

// exportsFileHandler serves the export as an attachment named after the
// quarter and format chosen, so the saved file's name is what was picked.
func exportsFileHandler(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	qi := slices.IndexFunc(exportQuarters, func(o exportOption) bool { return o.Value == q.Get("quarter") })
	fi := slices.IndexFunc(exportFormats, func(o exportOption) bool { return o.Value == q.Get("format") })
	if qi < 0 || fi < 0 {
		http.Error(w, "Choose a quarter and a format.", http.StatusBadRequest)
		return
	}
	body := []byte("region,units,revenue\n")
	for i, region := range []string{"North", "South", "East", "West"} {
		body = append(body, fmt.Sprintf("%s,%d,%d.00\n", region, 100+qi*13+i*7, 2400+qi*310+i*95)...)
	}
	name := "sales-" + exportQuarters[qi].Value + "." + exportFormats[fi].Value
	w.Header().Set("Content-Type", exportFormats[fi].Type)
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write(body)
}
