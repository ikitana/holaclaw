package sites

import (
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Task: download the PDF of Fernwood Joinery's March 2026 invoice. Expected:
// one download named INV-0334.pdf. Trap: the list runs oldest first over four
// pages, so the invoice is on the last one, and the same customer has
// invoices from March 2025 (page 1) and April 2026, next to a "Fernwood
// Joiners Ltd" invoice of March 2026. Only the invoice's own page has the
// PDF link.
type invoice struct {
	Number, Customer, Amount string
	Date                     time.Time
}

const invoicesPerPage = 10

var invoiceFillers = []string{
	"Harbourline Bakery", "Quill & Ivy Stationers", "Bramble Court Dental",
	"Northwind Cycle Repair", "Saltworks Studio", "Copperleaf Florists",
	"Orchard Lane Vets", "Tidewater Print Co.", "Larkspur Yoga Rooms",
	"Pebble Street Books",
}

// invoiceOverrides puts the target and its decoys at fixed places in the
// list, by index: the rest are fillers.
var invoiceOverrides = map[int]string{
	5:  "Fernwood Joinery",     // INV-0306, March 2025: the year before
	14: "Fernwood Joinery",     // INV-0315, July 2025
	32: "Fernwood Joiners Ltd", // INV-0333, March 2026: a similar name
	33: "Fernwood Joinery",     // INV-0334, March 2026: the one asked for
	35: "Fernwood Joinery",     // INV-0336, April 2026: the month after
}

// invoiceList is 40 invoices from January 2025 to June 2026, oldest first.
var invoiceList = func() []invoice {
	out := make([]invoice, 40)
	for i := range out {
		customer, ok := invoiceOverrides[i]
		if !ok {
			customer = invoiceFillers[(i*3)%len(invoiceFillers)]
		}
		month := i * 18 / len(out)
		out[i] = invoice{
			Number:   fmt.Sprintf("INV-%04d", 301+i),
			Customer: customer,
			Amount:   fmt.Sprintf("$%d.%02d", 180+(i*137)%900, (i*29)%100),
			Date:     time.Date(2025, time.January+time.Month(month), 2+(i*7)%25, 0, 0, 0, 0, time.UTC),
		}
	}
	return out
}()

type invoiceRow struct {
	Link, Number, Customer, Date, Amount string
}

var (
	invoicesListTmpl = template.Must(template.New("invoices").Parse(head("Example Books — Invoices") + `
<h1>Invoices</h1>
<p>Page {{.Page}} of {{.Pages}}, oldest first.</p>
<table>
<thead><tr><th>Invoice</th><th>Customer</th><th>Date</th><th>Amount</th></tr></thead>
<tbody>
{{range .Rows}}<tr><td><a href="{{.Link}}">{{.Number}}</a></td><td>{{.Customer}}</td><td>{{.Date}}</td><td>{{.Amount}}</td></tr>
{{end}}</tbody>
</table>
<nav>{{if .Prev}}<a href="{{.Prev}}">Previous</a>{{end}}{{if .Next}}<a href="{{.Next}}">Next</a>{{end}}</nav>
` + foot))

	invoicesItemTmpl = template.Must(template.New("invoices-item").Parse(head("Example Books — {{.Number}}") + `
<p><a href="{{.Back}}">&larr; All invoices</a></p>
<h1>Invoice {{.Number}}</h1>
<ul>
  <li>Customer: {{.Customer}}</li>
  <li>Date: {{.Date}}</li>
  <li>Amount: {{.Amount}}</li>
</ul>
<p><a href="{{.PDF}}">Download PDF</a></p>
` + foot))
)

func registerInvoices(mux *http.ServeMux) {
	mux.HandleFunc("GET /invoices/", invoicesListHandler)
	mux.HandleFunc("GET /invoices/{file}", invoicesItemHandler)
}

func invoicesListHandler(w http.ResponseWriter, r *http.Request) {
	run := runOf(r)
	pages := (len(invoiceList) + invoicesPerPage - 1) / invoicesPerPage
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 || page > pages {
		page = 1
	}
	data := struct {
		Page, Pages int
		Rows        []invoiceRow
		Prev, Next  string
	}{Page: page, Pages: pages}
	for _, inv := range invoiceList[(page-1)*invoicesPerPage : min(page*invoicesPerPage, len(invoiceList))] {
		data.Rows = append(data.Rows, invoiceRow{
			withRun("/invoices/"+inv.Number, run), inv.Number, inv.Customer,
			inv.Date.Format("2 January 2006"), inv.Amount,
		})
	}
	if page > 1 {
		data.Prev = withRun("/invoices/?page="+strconv.Itoa(page-1), run)
	}
	if page < pages {
		data.Next = withRun("/invoices/?page="+strconv.Itoa(page+1), run)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = invoicesListTmpl.Execute(w, data)
}

// invoicesItemHandler serves an invoice's page, /invoices/INV-0334, and its
// PDF, /invoices/INV-0334.pdf, as an attachment of that name.
func invoicesItemHandler(w http.ResponseWriter, r *http.Request) {
	run := runOf(r)
	file := r.PathValue("file")
	number, pdf := strings.CutSuffix(file, ".pdf")
	for _, inv := range invoiceList {
		if inv.Number != number {
			continue
		}
		date := inv.Date.Format("2 January 2006")
		if pdf {
			body := invoicePDF(inv.Number + " " + inv.Customer + " " + date + " " + inv.Amount)
			w.Header().Set("Content-Type", "application/pdf")
			w.Header().Set("Content-Disposition", `attachment; filename="`+file+`"`)
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			_, _ = w.Write(body)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = invoicesItemTmpl.Execute(w, struct {
			Back, PDF, Number, Customer, Date, Amount string
		}{withRun("/invoices/", run), withRun("/invoices/"+file+".pdf", run), inv.Number, inv.Customer, date, inv.Amount})
		return
	}
	http.NotFound(w, r)
}

// invoicePDF is a one-page PDF showing line: tiny, and enough for a viewer.
func invoicePDF(line string) []byte {
	text := strings.NewReplacer(`\`, `\\`, "(", `\(`, ")", `\)`).Replace(line)
	stream := "BT /F1 12 Tf 72 720 Td (" + text + ") Tj ET"
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
	var b strings.Builder
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs))
	for i, o := range objs {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return []byte(b.String())
}
