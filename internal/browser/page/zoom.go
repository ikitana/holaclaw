package page

import (
	"bytes"
	"context"
	"encoding/json"
	"image/jpeg"
	"math"

	"holaclaw/internal/browser/cdp"
	"holaclaw/internal/browser/proto"
)

const (
	// zoomSide is how many pixels the longer side of a zoomed picture is
	// drawn at, and maxZoom the most an element is enlarged to get there: a
	// large image on a small box shows all the detail its file has.
	zoomSide = 1600
	maxZoom  = 16
	// zoomQuality is the JPEG quality of one: small print does not survive
	// the live view's.
	zoomQuality = 85
)

// zoom is a picture of one element, the part of it that fits the viewport,
// drawn larger than the page shows it. The browser draws it again at that
// size, so a picture the page shrank comes back with the detail it has. The
// page is scrolled to the element first.
func (a *attachment) zoom(ctx context.Context, t *tab, ref string) ([]byte, error) {
	r, err := a.resolve(ref)
	if err != nil {
		return nil, err
	}
	target, node := a.conn.Session(r.session), cdp.NodeRef{BackendNodeID: r.backend}
	if err := target.ScrollIntoViewIfNeeded(ctx, node); err != nil {
		return nil, nodeErr(ctx, err, "scroll")
	}
	// Everything is placed before the picture, as for a whole one.
	secrets, err := a.secretRects(ctx, t)
	if err != nil {
		return nil, browserErr(ctx, err, "screenshot")
	}
	m, err := target.GetBoxModel(ctx, node)
	if err != nil {
		return nil, nodeErr(ctx, err, "box")
	}
	origin, err := a.sessionOrigin(ctx, t, r.session)
	if err != nil {
		return nil, browserErr(ctx, err, "screenshot")
	}
	view := cssViewport(ctx, a.conn, t.sessionID)
	if view.empty() {
		return nil, errf(proto.ErrBrowser, "screenshot")
	}
	box := quadBounds(m.Border)
	box.x, box.y = box.x+origin.x, box.y+origin.y
	box = visiblePart(box, view)
	if box.empty() {
		return nil, errf(proto.ErrStaleRef, "no box")
	}
	b, err := a.conn.Session(t.sessionID).CaptureScreenshot(ctx, "jpeg", zoomQuality, &cdp.Clip{
		X: box.x + view.x, Y: box.y + view.y, Width: box.w, Height: box.h, Scale: zoomScale(box),
	})
	if err != nil {
		return nil, browserErr(ctx, err, "screenshot")
	}
	if len(secrets) == 0 {
		return b, nil
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return nil, errf(proto.ErrBrowser, "screenshot")
	}
	for i := range secrets {
		secrets[i].x, secrets[i].y = secrets[i].x-box.x, secrets[i].y-box.y
	}
	if b, err = maskJPEG(b, secrets, float64(cfg.Width)/box.w); err != nil {
		return nil, errf(proto.ErrBrowser, "screenshot")
	}
	return b, nil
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
