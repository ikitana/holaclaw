//go:build linux

package page

import (
	"strings"
	"testing"

	"holaclaw/internal/browser/proto"
)

// zoomHTML is a page with the same button twice.
const zoomHTML = `<!doctype html><html><head><title>zoom</title></head>
<body style="margin:0;height:5000px">
<button>Photo</button><button>Photo</button><a href="/other">Leave</a>
</body></html>`

// A read ranked by other words leaves an element its ref, two of the same
// name included, and a page that was left takes them all.
func TestIntegrationRefsOutliveARead(t *testing.T) {
	e := open(t, "alpha")
	goTo(t, e, "alpha", "/zoom")
	photos := func(o proto.Observation) string {
		var refs []string
		for _, c := range o.Candidates {
			if c.Name == "Photo" {
				refs = append(refs, c.Ref)
			}
		}
		return strings.Join(refs, " ")
	}
	first := photos(observe(t, e, "alpha", proto.ObserveRequest{}))
	if len(strings.Fields(first)) != 2 {
		t.Fatalf("the page has photos %q, want two", first)
	}
	if again := photos(observe(t, e, "alpha", proto.ObserveRequest{Hints: []string{"leave"}})); again != first {
		t.Errorf("the photos were %q and are %q", first, again)
	}
	goTo(t, e, "alpha", "/zoom")
	if again := photos(observe(t, e, "alpha", proto.ObserveRequest{})); again == first {
		t.Errorf("a new document kept the refs %q", first)
	}
	res, err := e.Act(ctxT(t), "alpha", proto.Action{Kind: proto.ActClick, Ref: strings.Fields(first)[0]})
	if !isCode(err, proto.ErrStaleRef) || res.Code != proto.ErrStaleRef {
		t.Errorf("a ref of the page that was left = %+v, %v", res, err)
	}
}
