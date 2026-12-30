package page

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"slices"
	"testing"
)

// The fields a screenshot masks are the ones the observation reports with no
// value, and only where they are drawn.
func TestSecretNodes(t *testing.T) {
	b := newDOM()
	root := b.el(-1, "html")
	body := b.el(root, "body")
	b.el(body, "input", "type", "text")
	pass := b.el(body, "input", "type", "Password")
	card := b.el(body, "input", "type", "text", "autocomplete", "section-pay cc-number")
	code := b.el(body, "input", "autocomplete", "one-time-code")
	b.unbox(b.el(body, "input", "type", "password"))
	snap, _ := b.build()

	want := []int64{backendOf(pass), backendOf(card), backendOf(code)}
	if got := secretNodes(snap); !slices.Equal(got, want) {
		t.Errorf("secret nodes = %v, want %v", got, want)
	}
}

// shade is the colour of one pixel, in 8 bits a channel.
func shade(img image.Image, x, y int) (r, g, b uint32) {
	r, g, b, _ = img.At(x, y).RGBA()
	return r >> 8, g >> 8, b >> 8
}

// A mask covers its box in the image's own pixels and nothing far from it, and
// an image no box touches comes back as it was.
func TestMaskJPEG(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 400, 300))
	draw.Draw(src, src.Bounds(), image.White, image.Point{}, draw.Src)
	red := image.NewUniform(color.RGBA{R: 255, A: 255})
	draw.Draw(src, image.Rect(100, 60, 300, 120), red, image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, src, nil); err != nil {
		t.Fatal(err)
	}

	// A box in CSS pixels on a screen that draws two pixels for each.
	out, err := maskJPEG(buf.Bytes(), []rect{{x: 50, y: 30, w: 100, h: 30}}, 2)
	if err != nil {
		t.Fatalf("maskJPEG: %v", err)
	}
	img, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil || img.Bounds() != src.Bounds() {
		t.Fatalf("masked image: %v, %v", img.Bounds(), err)
	}
	for _, p := range []image.Point{{100, 60}, {200, 90}, {299, 119}} {
		if r, g, b := shade(img, p.X, p.Y); r > 40 || g > 40 || b > 40 {
			t.Errorf("pixel %v is %d,%d,%d: the field shows through", p, r, g, b)
		}
	}
	if r, g, b := shade(img, 200, 200); r < 215 || g < 215 || b < 215 {
		t.Errorf("a pixel far from the field is %d,%d,%d", r, g, b)
	}

	same, err := maskJPEG(buf.Bytes(), []rect{{x: 900, y: 900, w: 50, h: 20}}, 2)
	if err != nil || !bytes.Equal(same, buf.Bytes()) {
		t.Errorf("an image with no field on it was changed: %v", err)
	}
	if _, err := maskJPEG([]byte("not a jpeg"), []rect{{w: 10, h: 10}}, 1); err == nil {
		t.Error("an image that cannot be read was not an error")
	}
}

// A secret field is placed by its border box, and an out-of-process iframe the
// tab has no session for is covered whole, by the content box of its frame
// element. One of another tab is left alone.
func TestSecretRects(t *testing.T) {
	f := newFakeCDP(t)
	s := &session{e: testEngineNoBrowser(t), agent: "alpha"}
	at := &attachment{s: s, conn: f.conn, bs: f.conn.Session(""), tabs: map[string]*tab{}}
	tb := &tab{targetID: "T1", sessionID: "S1", frames: map[string]string{}}

	b := newDOM()
	body := b.el(b.el(-1, "html"), "body")
	b.el(body, "input", "autocomplete", "cc-csc")
	snap, _ := b.build()
	f.result("DOMSnapshot.captureSnapshot", snap)
	f.result("DOM.getBoxModel", map[string]any{"model": map[string]any{
		"border":  []float64{10, 20, 110, 20, 110, 50, 10, 50},
		"content": []float64{12, 22, 108, 22, 108, 48, 12, 48},
	}})
	f.result("Target.getTargets", map[string]any{"targetInfos": []map[string]any{
		{"targetId": "T1", "type": "page"},
		{"targetId": "F1", "type": "iframe"},
	}})

	// No document of the tab holds the frame.
	got, err := at.secretRects(t.Context(), tb)
	if want := []rect{{x: 10, y: 20, w: 100, h: 30}}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("secret boxes = %v, %v, want %v", got, err, want)
	}

	f.result("DOM.getFrameOwner", map[string]any{"backendNodeId": 7})
	got, err = at.secretRects(t.Context(), tb)
	want := []rect{{x: 10, y: 20, w: 100, h: 30}, {x: 12, y: 22, w: 96, h: 26}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("secret boxes with a frame = %v, %v, want %v", got, err, want)
	}
	if p, ok := f.sent("DOM.getFrameOwner"); !ok || !bytes.Contains(p, []byte(`"F1"`)) {
		t.Errorf("the frame was not looked for by its target id: %s", p)
	}
}

// A zoomed picture is of the part of the element the viewport shows, in whole
// pixels, and never drawn smaller than it is.
func TestZoomBox(t *testing.T) {
	view := rect{x: 0, y: 500, w: 1280, h: 800}
	if got, want := visiblePart(rect{x: 10.4, y: -20, w: 100.2, h: 2000}, view), (rect{x: 10, y: 0, w: 101, h: 800}); got != want {
		t.Errorf("visible part = %v, want %v", got, want)
	}
	if got := visiblePart(rect{x: 10, y: 900, w: 100, h: 50}, view); !got.empty() {
		t.Errorf("an element out of view has a part %v", got)
	}
	for side, want := range map[float64]float64{50: maxZoom, 512: 2, 3000: 1} {
		if got := zoomScale(rect{w: side, h: 10}); got != want {
			t.Errorf("an element %v wide is drawn %v times, want %v", side, got, want)
		}
	}
}
