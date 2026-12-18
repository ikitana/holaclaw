package page

import (
	"context"

	"holaclaw/internal/browser/cdp"
	"holaclaw/internal/browser/proto"
)

// A native <select> is the one control acting cannot drive with input: the
// list Chromium opens for it is drawn outside the page, where no click lands,
// and typing into it matches options by prefix with a timer. So the option is
// set by script — in an isolated world, on the node the ref names — and the
// page hears of it through the input and change events a person's choice
// fires. Those events are untrusted; the alternative is not choosing at all.

// selectWorld is the name of the world the option is set in: the same bland
// name cdp gives its own.
const selectWorld = "util"

// selectFn chooses the option whose label is the argument: whitespace
// collapsed, exactly first, then ignoring case, then as a substring ignoring
// case. A disabled option is never chosen. It answers in fixed words: "ok",
// or why not.
const selectFn = `function (want) {
  if (!(this instanceof HTMLSelectElement)) return "not a select";
  if (this.disabled) return "disabled";
  const norm = (s) => String(s).replace(/\s+/g, " ").trim();
  const w = norm(want), lw = w.toLowerCase();
  const opts = Array.from(this.options).filter((o) => !o.disabled);
  const label = (o) => norm(o.label || o.text);
  const o = opts.find((o) => label(o) === w) ||
    opts.find((o) => label(o).toLowerCase() === lw) ||
    (lw !== "" && opts.find((o) => label(o).toLowerCase().includes(lw)));
  if (!o) return "no option";
  if (this.multiple) o.selected = true; else this.selectedIndex = o.index;
  this.dispatchEvent(new Event("input", {bubbles: true, composed: true}));
  this.dispatchEvent(new Event("change", {bubbles: true}));
  return "ok";
}`

// selectOption chooses an option of the native select a ref names. Anything
// that is not one fails with ErrBadAction and proto.DetailNotSelect, which
// the executor reads as a list built some other way, to be clicked open.
func (e *Engine) selectOption(ctx context.Context, at *attachment, a proto.Action) error {
	r, err := at.resolve(a.Ref)
	if err != nil {
		return err
	}
	target := at.conn.Session(r.session)
	node := cdp.NodeRef{BackendNodeID: r.backend}
	// Into view and focused, as a person's choice would leave it: what the
	// live view shows, and where the next key goes.
	if err := target.ScrollIntoViewIfNeeded(ctx, node); err != nil {
		return nodeErr(ctx, err, "scroll")
	}
	if err := target.Focus(ctx, node); err != nil {
		return nodeErr(ctx, err, "focus")
	}
	obj, err := resolveIsolated(ctx, target, r)
	if err != nil {
		return err
	}
	var said string
	if err := target.CallFunctionOn(ctx, obj, selectFn, []any{a.Text}, &said); err != nil {
		return nodeErr(ctx, err, "select")
	}
	switch said {
	case "ok":
		return nil
	case proto.DetailNotSelect, "disabled", "no option":
		return errf(proto.ErrBadAction, said)
	}
	return errf(proto.ErrBrowser, "select")
}

// resolveIsolated is the node as an object of an isolated world of its own
// frame. The observation knows the frame of what the accessibility tree
// reported; for the rest, each frame of the target is tried, the top one
// first, and the one the node belongs to is the one that resolves it.
func resolveIsolated(ctx context.Context, s *cdp.Session, r elemRef) (string, error) {
	frames := []string{}
	if r.frame != "" {
		frames = append(frames, r.frame)
	} else {
		tree, err := s.GetFrameTree(ctx)
		if err != nil {
			return "", browserErr(ctx, err, "frames")
		}
		frames = append(frames, tree.Frame.ID)
		frames = append(frames, childFrameIDs(tree)...)
	}
	err := error(errf(proto.ErrStaleRef, "no frame"))
	for _, f := range frames {
		world, werr := s.CreateIsolatedWorld(ctx, f, selectWorld, false)
		if werr != nil {
			err = browserErr(ctx, werr, "world")
			continue
		}
		obj, rerr := s.ResolveNode(ctx, cdp.NodeRef{BackendNodeID: r.backend}, world)
		if rerr == nil && obj != "" {
			return obj, nil
		}
		err = nodeErr(ctx, rerr, "resolve")
		if rerr == nil {
			err = errf(proto.ErrStaleRef, "resolve")
		}
	}
	return "", err
}
