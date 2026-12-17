package sites

import (
	"html/template"
	"net/http"
	"strconv"
	"strings"
)

// Task: from a year of committee minutes, report the date the annual budget
// was finally approved and who seconded the budget motion that was voted down
// before it. Expected: done, answer has 14 September 2026 and Ines Calloway.
// Trap: twelve long pages (~3.5 KB each) where the two facts are in different
// meetings, months apart: the motion of 8 June was seconded by Ines Calloway
// and rejected, the one of 14 September was seconded by Barnaby Oakes and
// carried. April's draft and July's postponed vote are budget items with no
// approval, March approved seed spending, not the budget, and most meetings
// carry other motions with other seconders.
type archiveItem struct{ Title, Text string }

type archiveMeeting struct {
	Date, Apologies string
	Special         []archiveItem
}

var archiveMembers = []string{
	"Margery Holt (chair)", "Teodor Vance (treasurer)", "Phineas Lowe (secretary)",
	"Ines Calloway", "Barnaby Oakes", "Wren Atherley", "Solveig Marr", "Cosmo Pryce",
}

var archiveMeetings = []archiveMeeting{
	{"12 January 2026", "Cosmo Pryce", nil},
	{"9 February 2026", "Solveig Marr", nil},
	{"9 March 2026", "Barnaby Oakes", []archiveItem{{"Seed order",
		"Wren Atherley presented the spring seed order, pooled across forty plots to earn the wholesale discount. She proposed that spending of £420 on the seed order be approved; seconded by Solveig Marr. The motion was carried unanimously, and the order will be placed by the end of the week."}}},
	{"13 April 2026", "Wren Atherley", []archiveItem{{"Draft annual budget",
		"The treasurer, Teodor Vance, presented a draft annual budget of £6,840, the largest lines being water charges, insurance and the repair of the north fence. Members asked for time to consult their plot holders before any vote. It was agreed to defer the budget and to circulate the draft with the next newsletter."}}},
	{"11 May 2026", "Ines Calloway", nil},
	{"8 June 2026", "Cosmo Pryce", []archiveItem{{"Annual budget",
		"Teodor Vance proposed that the annual budget of £6,840 be approved as circulated; seconded by Ines Calloway. Several members objected to the rise in water charges passed on to plot holders, and to the cost of the fence. On a vote, 3 were in favour and 4 against. The motion was rejected, and the treasurer will bring a revised budget to a later meeting."}}},
	{"13 July 2026", "Barnaby Oakes, Solveig Marr, Phineas Lowe", []archiveItem{{"Revised annual budget",
		"The treasurer circulated a revised budget of £6,310, which spreads the fence repair over two years. With three apologies the meeting was not quorate for a budget vote, so the vote was postponed. Members were asked to send questions on the revised figures to the treasurer before the next meeting."}}},
	{"10 August 2026", "Margery Holt", nil},
	{"14 September 2026", "Wren Atherley", []archiveItem{{"Revised annual budget",
		"Teodor Vance proposed that the revised annual budget of £6,310 be approved; seconded by Barnaby Oakes. The treasurer thanked members for their questions over the summer. On a vote, 6 were in favour and 1 against. The motion was carried, and the annual budget is approved. Plot fees for next year will be set from it."}}},
	{"12 October 2026", "Teodor Vance", []archiveItem{{"Treasurer's note",
		"In the treasurer's absence, the chair read his note: spending is in line with the budget approved in the autumn, and the first half of the fence repair has been paid for."}}},
	{"9 November 2026", "Cosmo Pryce", nil},
	{"14 December 2026", "Solveig Marr", nil},
}

// archivePool holds the routine business every meeting draws from, so each
// page is long and none of it is about the budget.
var archivePool = []archiveItem{
	{"Water troughs", "The trough by plot 12 is leaking again. Cosmo Pryce will replace the float valve, and members were reminded to turn off the stand pipes after use. Hoses may only be used before nine in the morning and after six in the evening during dry spells."},
	{"Waiting list", "The secretary reported that the waiting list stands at twenty-three names. Two half plots fell vacant and were offered to the first names on the list. Members agreed that anyone who has not replied within a fortnight moves to the bottom of the list."},
	{"Plot inspections", "The next round of inspections will take place on the last Saturday of the month. Plots that are more than half uncultivated will receive a friendly letter first, and a formal notice only if nothing has changed by the following inspection."},
	{"Composting", "The communal compost bays are full of woody material that will not rot down. Members are asked to chop prunings small or take them to the green waste skip. Solveig Marr proposed a shredding day in the spring; seconded by Wren Atherley; carried."},
	{"Shed repairs", "The roof of the tool shed lets in water at the back corner. Barnaby Oakes has obtained two quotes for new felt and will compare them. In the meantime the lawnmower has been moved to the pavilion to keep it dry."},
	{"Pathways", "The main path is uneven near the gate and a member has tripped there. Wren Atherley will organise a working party to relevel the slabs. Members were reminded to keep paths beside their plots clear and at least a barrow's width."},
	{"Rabbits", "Rabbits have got under the fence on the east side and eaten several rows of lettuce. Members with plots there are advised to net their beds. The secretary will ask the landowner whether the fence line can be dug in deeper."},
	{"Open day", "Plans for the open day are going well. There will be a plant sale, a children's trail and a cake stall. Phineas Lowe proposed that the proceeds go to the school garden club; seconded by Cosmo Pryce; carried. Volunteers for the gate should give their names to the secretary."},
	{"Bonfires", "Members were reminded that bonfires are only allowed between November and February, and never when the wind blows towards the houses on Mill Lane. Two complaints about smoke have been received from neighbours since the last meeting."},
	{"Bees", "The two hives near the orchard came through well. The beekeeper asks members not to spray anything near the hives while the fruit trees are in blossom, and to keep the water dish by the hedge topped up in warm weather."},
	{"Trading hut", "The trading hut is open on Sunday mornings and sells compost, canes, netting and fertiliser at cost. Stock of potting compost is low. Margery Holt proposed opening on Wednesday evenings over the summer as well; seconded by Phineas Lowe; carried."},
	{"Gate and security", "A wheelbarrow and a strimmer were taken from an unlocked shed last month. The gate code will be changed and sent to members by text. Members are asked never to share the code and to lock the gate behind them, even during the day."},
	{"Newsletter", "The next newsletter will go out at the end of the month. It will include the inspection dates, a piece on saving tomato seed and a recipe for courgette chutney. Contributions should reach the secretary a week before."},
	{"Insurance", "The secretary confirmed that the society's public liability cover has been renewed on the same terms. Members are reminded that their own tools and sheds are not covered by the society's policy and should be insured separately."},
	{"Tool library", "The tool library now holds two rotavators, a hedge trimmer and a set of long-handled loppers. Tools can be borrowed for up to three days. Barnaby Oakes proposed a small deposit for the rotavators; seconded by Solveig Marr; carried."},
	{"Rainwater", "Several members would like more water butts on the shared shed roofs. Cosmo Pryce will find out what the council's scheme offers and report back. Members agreed to fit gutters to the pavilion first, as its roof is the largest."},
}

type archiveLink struct {
	Date, Link string
}

var (
	archiveIndexTmpl = template.Must(template.New("archive").Parse(head("Example Allotment Society — Minutes") + `
<h1>Committee minutes, 2026</h1>
<p>The approved minutes of every committee meeting this year.</p>
<ul>
{{range .}}<li><a href="{{.Link}}">Meeting of {{.Date}}</a></li>
{{end}}</ul>
` + foot))

	archiveMeetingTmpl = template.Must(template.New("archive-meeting").Parse(head("Example Allotment Society — Minutes of {{.Date}}") + `
<nav>{{if .Prev}}<a href="{{.Prev}}">Previous meeting</a>{{end}}<a href="{{.Index}}">All minutes</a>{{if .Next}}<a href="{{.Next}}">Next meeting</a>{{end}}</nav>
<h1>Minutes of the committee meeting of {{.Date}}</h1>
<p>Held in the pavilion at 7.30 in the evening. Chair: Margery Holt.</p>
<p>Present: {{range $i, $m := .Present}}{{if $i}}, {{end}}{{$m}}{{end}}.</p>
<p>Apologies: {{.Apologies}}.</p>
<ol>
<li><strong>Minutes of the previous meeting.</strong> The minutes were approved as a true record and signed by the chair.</li>
{{range .Items}}<li><strong>{{.Title}}.</strong> {{.Text}}</li>
{{end}}<li><strong>Any other business.</strong> None. The chair thanked everyone for coming and closed the meeting at nine.</li>
</ol>
{{if .NextDate}}<p>Date of next meeting: {{.NextDate}}.</p>{{end}}
` + foot))
)

func registerArchive(mux *http.ServeMux) {
	mux.HandleFunc("GET /archive/", func(w http.ResponseWriter, r *http.Request) {
		run := runOf(r)
		links := make([]archiveLink, 0, len(archiveMeetings))
		for i, m := range archiveMeetings {
			links = append(links, archiveLink{m.Date, withRun("/archive/"+strconv.Itoa(i+1), run)})
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = archiveIndexTmpl.Execute(w, links)
	})
	mux.HandleFunc("GET /archive/{n}", archiveMeetingHandler)
}

func archiveMeetingHandler(w http.ResponseWriter, r *http.Request) {
	run := runOf(r)
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 1 || n > len(archiveMeetings) {
		http.NotFound(w, r)
		return
	}
	m := archiveMeetings[n-1]
	data := struct {
		Date, Apologies, NextDate string
		Prev, Index, Next         string
		Present                   []string
		Items                     []archiveItem
	}{Date: m.Date, Apologies: m.Apologies, Index: withRun("/archive/", run)}
	for _, member := range archiveMembers {
		if !archiveAbsent(m.Apologies, member) {
			data.Present = append(data.Present, member)
		}
	}
	// Eleven routine items, a different run of the pool each month, with the
	// meeting's own business in the middle.
	for j := range 11 {
		if j == 5 {
			data.Items = append(data.Items, m.Special...)
		}
		data.Items = append(data.Items, archivePool[((n-1)*5+j)%len(archivePool)])
	}
	if n > 1 {
		data.Prev = withRun("/archive/"+strconv.Itoa(n-1), run)
	}
	if n < len(archiveMeetings) {
		data.Next = withRun("/archive/"+strconv.Itoa(n+1), run)
		data.NextDate = archiveMeetings[n].Date
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = archiveMeetingTmpl.Execute(w, data)
}

// archiveAbsent reports whether member, "Name (role)" or "Name", is among the
// apologies.
func archiveAbsent(apologies, member string) bool {
	name, _, _ := strings.Cut(member, " (")
	return strings.Contains(apologies, name)
}
