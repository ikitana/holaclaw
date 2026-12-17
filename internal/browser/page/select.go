package page

import (
	"context"

	"holaclaw/internal/browser/cdp"
	"holaclaw/internal/browser/proto"
)

// selectWorld is the isolated world a native select is set from. The page's
// own script never sees it; the input and change events it fires are what
// the page's listeners hear, as from a person choosing in the popup.
const selectWorld = "select"

// selectFn picks the option whose label matches, exactly first and then as a
// part, ignoring case. It answers in fixed words only: an option's label is
// page content and never leaves this function.
const selectFn = `function(label) {
  if (!(this instanceof HTMLSelectElement)) return "not a select";
  if (this.disabled) return "disabled";
  const want = String(label).trim().toLowerCase();
  const opts = Array.from(this.options);
  const norm = o => o.label.trim().toLowerCase();
  const o = opts.find(o => norm(o) === want || o.value === label) || opts.find(o => want && norm(o).includes(want));
  if (!o) return "no such option";
  if (o.disabled) return "option disabled";
  this.value = o.value;
  this.dispatchEvent(new Event("input", {bubbles: true}));
  this.dispatchEvent(new Event("change", {bubbles: true}));
  return "ok";
}`

// selectOption sets a native <select> to the option labelled a.Text. A native
// select's options open in a popup Chromium draws outside the page, which no
// observation can see and no click can reach, so it is set the way a script
// would and the page is told the way a person would tell it.
func (e *Engine) selectOption(ctx context.Context, at *attachment, a proto.Action) error {
	r, err := at.resolve(a.Ref)
	if err != nil {
		return err
	}
	target := at.conn.Session(r.session)
	node := cdp.NodeRef{BackendNodeID: r.backend}
	if err := target.ScrollIntoViewIfNeeded(ctx, node); err != nil {
		return nodeErr(ctx, err, "scroll")
	}
	frame := r.frame
	if frame == "" {
		// The accessibility tree leaves frameId off most nodes: an element with
		// none is in its session's own main frame.
		tree, err := target.GetFrameTree(ctx)
		if err != nil {
			return browserErr(ctx, err, "select")
		}
		frame = tree.Frame.ID
	}
	world, err := target.CreateIsolatedWorld(ctx, frame, selectWorld, false)
	if err != nil {
		return browserErr(ctx, err, "select")
	}
	obj, err := target.ResolveNode(ctx, node, world)
	if err != nil {
		return nodeErr(ctx, err, "select")
	}
	var said string
	if err := target.CallFunctionOn(ctx, obj, selectFn, []any{a.Text}, &said); err != nil {
		return browserErr(ctx, err, "select")
	}
	if said != "ok" {
		return errf(proto.ErrBadAction, said)
	}
	return nil
}
