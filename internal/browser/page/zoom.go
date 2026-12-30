package page

import (
	"context"
	"encoding/json"
	"math"
	"time"

	"holaclaw/internal/browser/cdp"
	"holaclaw/internal/browser/proto"
)

const (
	// zoomSide is how many pixels the longer side of a zoomed picture is
	// drawn at, and maxZoom the most an element is enlarged to get there: a
	// large image on a small box shows all the detail its file has.
	zoomSide = 1024
	maxZoom  = 16
	// zoomQuality is the JPEG quality of one: small print does not survive
	// the live view's.
	zoomQuality = 85
)

// scrollSettle is how long a page is given to go quiet once it was scrolled.
const scrollSettle = 2 * time.Second

// zoom is a picture of one element, the part of it that fits the viewport,
// drawn larger than the page shows it. The browser draws it again at that
// size, so a picture the page shrank comes back with the detail it has. The
// page is scrolled to the element first, and given time to answer that: it may
// load what was out of view, or bring a header in.
func (e *Engine) zoom(ctx context.Context, at *attachment, t *tab, ref string) (proto.Screenshot, error) {
	r, err := at.resolve(ref)
	if err != nil {
		return proto.Screenshot{}, err
	}
	target, node := at.conn.Session(r.session), cdp.NodeRef{BackendNodeID: r.backend}
	lifecycle, unwatch := at.watch(t)
	defer unwatch()
	if err := target.ScrollIntoViewIfNeeded(ctx, node); err != nil {
		return proto.Screenshot{}, nodeErr(ctx, err, "scroll")
	}
	quiet, cancel := context.WithTimeout(ctx, scrollSettle)
	defer cancel()
	e.waitQuiet(quiet, at, t, lifecycle, proto.WaitQuiet)

	cut := false
	b, err := at.photograph(ctx, t, zoomQuality, func() (box, view rect, err error) {
		m, err := target.GetBoxModel(ctx, node)
		if err != nil {
			return box, view, nodeErr(ctx, err, "box")
		}
		origin, err := at.sessionOrigin(ctx, t, r.session)
		if err != nil {
			return box, view, browserErr(ctx, err, "screenshot")
		}
		if view = cssViewport(ctx, at.conn, t.sessionID); view.empty() {
			return box, view, errf(proto.ErrBrowser, "screenshot")
		}
		all := quadBounds(m.Border)
		all.x, all.y = all.x+origin.x, all.y+origin.y
		if box = visiblePart(all, view); box.empty() {
			return box, view, errf(proto.ErrStaleRef, "no box")
		}
		// A pixel less is a border on a fraction of one.
		cut = all.w > box.w+1 || all.h > box.h+1
		return box, view, nil
	})
	return proto.Screenshot{JPEG: b, Cut: cut && err == nil}, err
}

// cssViewport is where the viewport is on the page, in CSS pixels, as box models
// and clips are: viewport answers in the device's, like a snapshot.
func cssViewport(ctx context.Context, conn *cdp.Conn, sessionID string) rect {
	var m map[string]map[string]json.RawMessage
	if err := rawCall(ctx, conn, sessionID, "Page.getLayoutMetrics", nil, &m); err != nil {
		return rect{}
	}
	v := m["cssLayoutViewport"]
	return rect{
		x: jsonNumber(v, "pageX"), y: jsonNumber(v, "pageY"),
		w: jsonNumber(v, "clientWidth"), h: jsonNumber(v, "clientHeight"),
	}
}

// visiblePart is the part of a box, in the viewport's own pixels, that the
// viewport shows, grown to whole pixels: a clip that starts inside one would
// put the picture and its masks a fraction apart.
func visiblePart(box, view rect) rect {
	x0, y0 := math.Floor(max(box.x, 0)), math.Floor(max(box.y, 0))
	x1, y1 := math.Ceil(min(box.x+box.w, view.w)), math.Ceil(min(box.y+box.h, view.h))
	return rect{x: x0, y: y0, w: max(x1-x0, 0), h: max(y1-y0, 0)}
}

// zoomScale is how much larger an element of that size is drawn.
func zoomScale(box rect) float64 {
	return min(max(zoomSide/max(box.w, box.h), 1), maxZoom)
}
