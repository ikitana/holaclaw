package page

import (
	"strings"
	"testing"

	"holaclaw/internal/browser/proto"
)

// selectHTML reports what its change handler saw into the title: the value,
// and how many input events came before it. Next to the select is a list
// built out of a button, which is not one.
const selectHTML = `<!doctype html><html><head><title>select</title></head>
<body style="margin:0">
<select id="country" aria-label="Country" style="position:absolute;left:20px;top:20px;width:220px;height:30px">
<option value="">Choose one</option>
<option value="es">Spain</option>
<option value="pt">Portugal</option>
<option value="fr" disabled>France</option>
<option value="ic">Spain   (Canary
 Islands)</option>
</select>
<button id="fake" aria-haspopup="listbox" style="position:absolute;left:20px;top:80px;width:220px;height:30px">Pick a city</button>
<script>
var inputs = 0, sel = document.getElementById("country");
sel.addEventListener("input", function () { inputs++; });
sel.addEventListener("change", function () {
  document.title = "chose " + sel.value + " after " + inputs + " input";
});
</script>
</body></html>`

// selectInFrameHTML holds a select in a same-origin iframe, which writes its
// choice into the top page's title.
const selectInFrameHTML = `<!doctype html><html><head><title>select in frame</title></head>
<body style="margin:0">
<iframe src="/select-frame" width="300" height="100" style="position:absolute;left:20px;top:20px"></iframe>
</body></html>`

const selectFrameHTML = `<!doctype html><html><head><title>frame</title></head>
<body style="margin:0">
<select id="size" aria-label="Size" style="width:200px;height:30px">
<option>Small</option><option>Medium</option><option>Large</option>
</select>
<script>
var s = document.getElementById("size");
s.addEventListener("change", function () { parent.document.title = "frame chose " + s.value; });
</script>
</body></html>`

func selectAct(t *testing.T, e *Engine, agent, ref, label string) (proto.ActResult, error) {
	t.Helper()
	return e.Act(ctxT(t), agent, proto.Action{Kind: proto.ActSelect, Ref: ref, Text: label})
}

// An option is chosen by its label and the page's own handlers see it: the
// value, and an input event before the change. A label is matched exactly
// before it is matched as a substring, ignoring case.
func TestIntegrationSelect(t *testing.T) {
	e := open(t, "alpha")
	goTo(t, e, "alpha", "/select")

	obs := observe(t, e, "alpha", proto.ObserveRequest{})
	res, err := selectAct(t, e, "alpha", refOf(t, obs, "combobox", "Country"), "Spain")
	if err != nil || !res.OK {
		t.Fatalf("select: %+v %v", res, err)
	}
	if got := waitTitle(t, e, "alpha", func(s string) bool { return strings.HasPrefix(s, "chose") }); got != "chose es after 1 input" {
		t.Fatalf("title = %q, want the change handler to see es after one input event", got)
	}

	obs = observe(t, e, "alpha", proto.ObserveRequest{})
	res, err = selectAct(t, e, "alpha", refOf(t, obs, "combobox", "Country"), "canary")
	if err != nil || !res.OK {
		t.Fatalf("select by substring: %+v %v", res, err)
	}
	if got := waitTitle(t, e, "alpha", func(s string) bool { return strings.HasPrefix(s, "chose ic") }); !strings.HasPrefix(got, "chose ic") {
		t.Fatalf("title = %q, want the substring match", got)
	}
	obs = observe(t, e, "alpha", proto.ObserveRequest{})
	if c, _ := candidateOf(obs, refOf(t, obs, "combobox", "Country")); !strings.Contains(c.Value, "Canary") {
		t.Fatalf("the select's value = %q, want the Canary Islands", c.Value)
	}
}

// An option that is not there, or is disabled, and an element that is not a
// select are refused with bad_action, and the detail says which.
func TestIntegrationSelectRefused(t *testing.T) {
	e := open(t, "alpha")
	goTo(t, e, "alpha", "/select")

	for _, tc := range []struct {
		role, name, label, detail string
	}{
		{"combobox", "Country", "Atlantis", "no option"},
		{"combobox", "Country", "France", "no option"},
		{"button", "Pick a city", "Madrid", proto.DetailNotSelect},
	} {
		obs := observe(t, e, "alpha", proto.ObserveRequest{})
		res, err := selectAct(t, e, "alpha", refOf(t, obs, tc.role, tc.name), tc.label)
		if !isCode(err, proto.ErrBadAction) || res.Code != proto.ErrBadAction || res.Detail != tc.detail {
			t.Errorf("select %q in %s = %+v, %v; want bad_action %q", tc.label, tc.name, res, err, tc.detail)
		}
	}
	if obs := observe(t, e, "alpha", proto.ObserveRequest{}); obs.Title != "select" {
		t.Fatalf("title = %q: a refused select changed the page", obs.Title)
	}
}

// A select inside an iframe is chosen in the iframe's own document.
func TestIntegrationSelectInFrame(t *testing.T) {
	e := open(t, "alpha")
	goTo(t, e, "alpha", "/select-in-frame")

	var ref string
	waitFor(t, "the frame's select", func() bool {
		obs := observe(t, e, "alpha", proto.ObserveRequest{})
		for _, c := range obs.Candidates {
			if c.Role == "combobox" && c.Name == "Size" {
				ref = c.Ref
				return true
			}
		}
		return false
	})
	res, err := selectAct(t, e, "alpha", ref, "large")
	if err != nil || !res.OK {
		t.Fatalf("select: %+v %v", res, err)
	}
	if got := waitTitle(t, e, "alpha", func(s string) bool { return strings.HasPrefix(s, "frame chose") }); got != "frame chose Large" {
		t.Fatalf("title = %q", got)
	}
}
