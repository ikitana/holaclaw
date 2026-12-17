package sites

import (
	"html/template"
	"net/http"
	"strings"
)

// Task: of a library service's six branches, report which has the most staff
// and how many. Expected: done, answer names Elm Cross with 52. Trap: each
// count is one sentence buried in a long page about its branch (~4 KB), so
// every page has to be read and the counts carried from page to page; and
// the pages carry tempting other numbers: Quayside's 70 is a hiring plan,
// Hollin Bridge's 61 are volunteers, Ashby Vale's 55 is from 2019.
type branch struct {
	Slug, Name, Street, Opened string
	Staff, Decoy               string // the sentence with the count, and its decoy
	StaffAt, DecoyAt           int    // where they go among the generic paragraphs
}

var branchList = []branch{
	{"northgate", "Northgate", "14 Tannery Row", "1962",
		"Northgate employs 41 people, counting the part-time evening team.",
		"On a typical weekday around 300 visitors come through the doors, more on market days.",
		2, 6},
	{"saltmarsh", "Saltmarsh", "3 Ferry Lane", "1978",
		"A team of 38 staff runs the branch, two of them shared with the mobile library.",
		"The reading room seats 64, and it fills up quickly during exam season.",
		5, 1},
	{"elm-cross", "Elm Cross", "88 Weavers Street", "1931",
		"Altogether 52 members of staff work at Elm Cross, across the three floors.",
		"The building was extended in 1994, adding 12 study carrels and a second lift.",
		7, 3},
	{"quayside", "Quayside", "1 Chandlers Wharf", "2004",
		"Quayside's headcount stands at 47 today.",
		"After the planned extension the branch expects to grow to 70 staff by 2028.",
		1, 4},
	{"hollin-bridge", "Hollin Bridge", "27 Mill Green", "1955",
		"The branch has 29 paid staff.",
		"It is also supported by 61 volunteers, who run the reading groups and the home delivery round.",
		4, 8},
	{"ashby-vale", "Ashby Vale", "9 Orchard Parade", "1987",
		"Ashby Vale currently has 50 employees.",
		"Before the 2019 restructuring the branch had 55 staff, some of whom moved to the central archive.",
		6, 2},
}

// branchParagraphs are the generic body of every branch page, {name} being the
// branch's name: long enough that the count has to be looked for.
var branchParagraphs = []string{
	"{name} keeps the service's usual opening hours: 9 in the morning to 7 in the evening on weekdays, and 10 to 4 on Saturdays. The branch closes on public holidays, and on the first Monday of each month it opens at noon so that the team can attend training. Notices about closures are posted at the entrance and on the board by the returns desk.",
	"The lending collection at {name} covers fiction, non-fiction, large print, audiobooks and a growing shelf of graphic novels. Items can be reserved from any branch and collected here, usually within three working days. Overdue charges were abolished across the service some years ago, but members are still asked to return items on time so that others can borrow them.",
	"Every season the branch runs a programme of events: author talks, family craft mornings, a weekly conversation club for people learning the language, and a local history walk that starts from the front steps. Most events are free. Those that need materials ask for a small contribution, and places can be booked at the enquiry desk or by phone.",
	"{name} is step-free from the street, with an accessible toilet on the ground floor and a hearing loop at the main desk. Magnifiers and a reading machine are available on request. Assistance dogs are welcome throughout the building, and seating is placed along the main aisles for anyone who needs to rest.",
	"Public computers can be booked for an hour at a time, and the free wireless network reaches every floor. Printing and scanning are charged per page. On Tuesday afternoons a digital helper sits with anyone who wants to learn to send an email, fill in a form online or video-call their family, and no appointment is needed.",
	"The local studies corner at {name} holds maps, parish records, old newspapers on microfilm and a collection of photographs donated by residents. Some of the most fragile material can only be viewed by appointment. Researchers are asked to use pencils, not pens, and to handle the photographs with the cotton gloves kept in the drawer beneath the map table.",
	"Children's services include rhyme time for babies and toddlers, a homework club after school, and a summer reading challenge that hands out a medal to everyone who finishes it. School classes visit on weekday mornings by arrangement. The children's library has its own small garden, which the youngest readers help to plant in spring.",
	"Meeting rooms at {name} can be hired by community groups at a reduced rate, and by businesses at the standard rate. The larger room holds a projector and a screen, and tea and coffee can be arranged with a day's notice. Bookings are taken up to three months in advance, and cancellations need at least two days' warning.",
	"Buses stop directly outside the branch, and the nearest station is a ten-minute walk away. There is no car park, but on-street parking is free after six in the evening. Bicycle stands are provided by the side entrance, and a cargo bike from the home delivery round is often parked there too.",
}

var (
	branchesIndexTmpl = template.Must(template.New("branches").Parse(head("Example Libraries — Branches") + `
<h1>Our branches</h1>
<p>Open a branch to read about it.</p>
<ul>
{{range .}}<li><a href="{{.Link}}">{{.Name}}</a></li>
{{end}}</ul>
` + foot))

	branchesPageTmpl = template.Must(template.New("branches-page").Parse(head("Example Libraries — {{.Name}}") + `
<p><a href="{{.Back}}">&larr; All branches</a></p>
<h1>{{.Name}} branch</h1>
<p>{{.Address}}</p>
{{range .Paragraphs}}<p>{{.}}</p>
{{end}}` + foot))
)

func registerBranches(mux *http.ServeMux) {
	mux.HandleFunc("GET /branches/", func(w http.ResponseWriter, r *http.Request) {
		run := runOf(r)
		links := make([]shelfLink, 0, len(branchList))
		for _, b := range branchList {
			links = append(links, shelfLink{b.Name, withRun("/branches/"+b.Slug, run)})
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = branchesIndexTmpl.Execute(w, links)
	})
	mux.HandleFunc("GET /branches/{slug}", branchesPageHandler)
}

func branchesPageHandler(w http.ResponseWriter, r *http.Request) {
	for i, b := range branchList {
		if b.Slug != r.PathValue("slug") {
			continue
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = branchesPageTmpl.Execute(w, struct {
			Back, Name, Address string
			Paragraphs          []string
		}{withRun("/branches/", runOf(r)), b.Name, b.Street + ", opened in " + b.Opened, branchText(i, b)})
		return
	}
	http.NotFound(w, r)
}

// branchText is a branch's page body: the generic paragraphs in an order of
// its own, with the count and its decoy each appended to one of them.
func branchText(i int, b branch) []string {
	out := make([]string, len(branchParagraphs))
	for j := range out {
		k := (j + i*2) % len(branchParagraphs)
		out[j] = strings.ReplaceAll(branchParagraphs[k], "{name}", b.Name)
		if j == b.StaffAt {
			out[j] += " " + b.Staff
		}
		if j == b.DecoyAt {
			out[j] += " " + b.Decoy
		}
	}
	return out
}
