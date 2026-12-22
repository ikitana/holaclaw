package page

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/draw"
	"image/jpeg"

	"holaclaw/internal/browser/cdp"
)

// A screenshot shows what the observation leaves out: a card number, a
// security code or a one-time code is drawn in clear in its field. So the
// fields the DOM reader calls secret are painted over before the image leaves
// the engine, whoever it is for. A screenshot that cannot be masked is not
// returned at all.

// maskPad is how far a mask reaches past its field's border, in image pixels:
// a box is placed to a fraction of a pixel and JPEG smears an edge.
const maskPad = 2

// secretNodes are the secret fields of a snapshot that have a layout box, by
// backend node id.
func secretNodes(snap *cdp.Snapshot) []int64 {
	boxes, _, _ := readSnapshot(snap, 0, 0)
	var out []int64
	for di := range snap.Documents {
		d := newDocReader(snap, &snap.Documents[di])
		for i := range d.n {
			if d.tags[i] == "" || !d.isSecret(i) {
				continue
			}
			if id := d.doc.Nodes.BackendNodeID[i]; !boxes[id].empty() {
				out = append(out, id)
			}
		}
	}
	return out
}

// secretRects are the boxes to paint over on a picture of the tab: its secret
// fields, its iframes' included, in the CSS pixels of the tab's viewport. An
// out-of-process iframe the tab holds no session for is covered whole: nothing
// says what is in it.
func (a *attachment) secretRects(ctx context.Context, t *tab) ([]rect, error) {
	a.mu.Lock()
	sessions := []string{t.sessionID}
	known := make(map[string]bool, len(t.frames))
	for sid, target := range t.frames {
		sessions = append(sessions, sid)
		known[target] = true
	}
	a.mu.Unlock()
	var out []rect
	for _, sid := range sessions {
		sess := a.conn.Session(sid)
		snap, err := sess.CaptureSnapshot(ctx, cdp.SnapshotOptions{})
		if err != nil {
			return nil, err
		}
		ids := secretNodes(snap)
		if len(ids) == 0 {
			continue
		}
		at, err := a.sessionOrigin(ctx, t, sid)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			m, err := sess.GetBoxModel(ctx, cdp.NodeRef{BackendNodeID: id})
			if err != nil {
				return nil, err
			}
			r := quadBounds(m.Border)
			r.x, r.y = r.x+at.x, r.y+at.y
			out = append(out, r)
		}
	}
	targets, err := a.bs.GetTargets(ctx)
	if err != nil {
		return nil, err
	}
	for _, info := range targets {
		if info.Type != "iframe" || known[info.TargetID] {
			continue
		}
		// One that is on no document of this tab belongs to another tab, or
		// sits inside a frame that is covered already.
		if box, ok, err := a.frameBox(ctx, t, info.TargetID); err != nil {
			return nil, err
		} else if ok {
			out = append(out, box)
		}
	}
	return out, nil
}

// sessionOrigin is where the viewport of one of the tab's sessions starts in
// the tab's own.
func (a *attachment) sessionOrigin(ctx context.Context, t *tab, sid string) (rect, error) {
	if sid == t.sessionID {
		return rect{}, nil
	}
	a.mu.Lock()
	target := t.frames[sid]
	a.mu.Unlock()
	box, ok, err := a.frameBox(ctx, t, target)
	if err == nil && !ok {
		err = errors.New("page: a frame with no frame element")
	}
	return box, err
}

// frameBox is the content box of the frame element that holds an
// out-of-process iframe, in the tab's viewport; false when no document of the
// tab holds it. Measured on Chromium 153: a box model is in the viewport of
// its own target, so what is inside such a frame is placed by this box, and
// DOM.getFrameOwner finds the element in the parent's session by the frame's
// target id.
func (a *attachment) frameBox(ctx context.Context, t *tab, target string) (rect, bool, error) {
	a.mu.Lock()
	parents := []string{t.sessionID}
	for sid, id := range t.frames {
		if id != target {
			parents = append(parents, sid)
		}
	}
	a.mu.Unlock()
	for _, p := range parents {
		var owner struct {
			BackendNodeID int64 `json:"backendNodeId"`
		}
		err := rawCall(ctx, a.conn, p, "DOM.getFrameOwner", map[string]any{"frameId": target}, &owner)
		if err != nil || owner.BackendNodeID == 0 {
			continue // not the session the frame element is in
		}
		m, err := a.conn.Session(p).GetBoxModel(ctx, cdp.NodeRef{BackendNodeID: owner.BackendNodeID})
		if err != nil {
			return rect{}, false, err
		}
		at, err := a.sessionOrigin(ctx, t, p)
		if err != nil {
			return rect{}, false, err
		}
		box := quadBounds(m.Content)
		box.x, box.y = box.x+at.x, box.y+at.y
		return box, true, nil
	}
	return rect{}, false, nil
}

// quadBounds is the upright box around a quad.
func quadBounds(q cdp.Quad) rect {
	if len(q) < 8 {
		return rect{}
	}
	x0, y0, x1, y1 := q[0], q[1], q[0], q[1]
	for i := 2; i < 8; i += 2 {
		x0, x1 = min(x0, q[i]), max(x1, q[i])
		y0, y1 = min(y0, q[i+1]), max(y1, q[i+1])
	}
	return rect{x: x0, y: y0, w: x1 - x0, h: y1 - y0}
}

// pixelScale is how many pixels of a screenshot one CSS pixel takes, 0 when
// the browser does not say. Measured on Chromium 153: the visual viewport is
// reported in both, and a screenshot is in the device's.
func pixelScale(ctx context.Context, conn *cdp.Conn, sessionID string) float64 {
	var m map[string]map[string]json.RawMessage
	if err := rawCall(ctx, conn, sessionID, "Page.getLayoutMetrics", nil, &m); err != nil {
		return 0
	}
	css := jsonNumber(m["cssVisualViewport"], "clientWidth")
	if css <= 0 {
		return 0
	}
	return jsonNumber(m["visualViewport"], "clientWidth") / css
}

// maskJPEG paints the boxes black on a JPEG. The boxes are in CSS pixels and
// scale turns them into the image's. An image none of them touches is
// returned as it came.
func maskJPEG(data []byte, boxes []rect, scale float64) ([]byte, error) {
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	var masks []image.Rectangle
	for _, b := range boxes {
		m := image.Rect(
			int(b.x*scale)-maskPad, int(b.y*scale)-maskPad,
			int((b.x+b.w)*scale)+1+maskPad, int((b.y+b.h)*scale)+1+maskPad,
		).Intersect(img.Bounds())
		if !m.Empty() {
			masks = append(masks, m)
		}
	}
	if len(masks) == 0 {
		return data, nil
	}
	out := image.NewRGBA(img.Bounds())
	draw.Draw(out, out.Bounds(), img, img.Bounds().Min, draw.Src)
	for _, m := range masks {
		draw.Draw(out, m, image.Black, image.Point{}, draw.Src)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
