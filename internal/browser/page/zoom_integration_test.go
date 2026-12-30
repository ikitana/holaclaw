//go:build linux

package page

import (
	"bytes"
	"image/jpeg"
	"testing"

	"holaclaw/internal/browser/proto"
)

// zoomHTML is a page with an 800-pixel picture of stripes 4 pixels wide the page
// shows at an eighth of that, and a form with a password in it, both far down.
const zoomHTML = `<!doctype html><html><head><title>zoom</title></head>
<body style="margin:0;height:5000px">
<div role="button" aria-label="Label" tabindex="0" style="position:absolute;left:200px;top:2000px;width:100px;height:100px"></div>
<div role="button" aria-label="Card" tabindex="0" style="position:absolute;left:300px;top:3000px;width:400px;height:200px;background:#0f0">
<input type="password" value="hunter2" style="position:absolute;left:100px;top:50px;width:200px;height:40px;background:#f00;border:0"></div>
<script>
var c = document.createElement("canvas"); c.width = c.height = 800;
var g = c.getContext("2d"); g.fillStyle = "#fff"; g.fillRect(0, 0, 800, 800); g.fillStyle = "#000";
for (var x = 0; x < 800; x += 8) g.fillRect(x, 0, 4, 800);
var i = new Image(); i.src = c.toDataURL(); i.style.cssText = "width:100px;height:100px;display:block";
document.querySelector("[aria-label=Label]").append(i);
</script>
</body></html>`

// A zoomed picture has the detail the page shrank away, and the secret fields
// in it are masked where the zoom put them.
func TestIntegrationZoom(t *testing.T) {
	e := open(t, "alpha")
	goTo(t, e, "alpha", "/zoom")
	obs := observe(t, e, "alpha", proto.ObserveRequest{})

	shoot := func(name string) (dark, light, red, black, w, h int) {
		shot, err := e.Screenshot(ctxT(t), "alpha", proto.ScreenshotRequest{Ref: refOf(t, obs, "button", name)})
		if err != nil {
			t.Fatalf("Screenshot of %s: %v", name, err)
		}
		if shot.Cut {
			t.Errorf("%s fits the screen, and its picture is said to be cut", name)
		}
		img, err := jpeg.Decode(bytes.NewReader(shot.JPEG))
		if err != nil {
			t.Fatal(err)
		}
		b := img.Bounds()
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				r, g, bl := shade(img, x, y)
				if r < 70 && g < 70 && bl < 70 {
					dark++
				}
				if r > 185 && g > 185 && bl > 185 {
					light++
				}
				if r > 150 && g < 100 && bl < 100 {
					red++
				}
				if r < 40 && g < 40 && bl < 40 {
					black++
				}
			}
		}
		return dark, light, red, black, b.Dx(), b.Dy()
	}

	// Stripes half a pixel wide on the page are grey there, black and white
	// up close.
	dark, light, _, _, w, h := shoot("Label")
	if w < zoomSide-10 || h < zoomSide-10 {
		t.Fatalf("the picture is %d by %d, want about %d", w, h, zoomSide)
	}
	if all := w * h; dark < all/4 || light < all/4 {
		t.Errorf("%d dark and %d light pixels of %d: the zoom has no more detail than the page", dark, light, all)
	}

	_, _, red, black, w, _ := shoot("Card")
	scale := float64(w) / 400
	if want := int(200 * 40 * scale * scale); red != 0 || black < want || black > want*5/4 {
		t.Errorf("%d red and %d black pixels, want none and about %d: the password shows, or the mask is misplaced", red, black, want)
	}
}

// slideHTML is a page whose password field slides away for a while once the
// page is scrolled, whose box is taller than the screen, and which never stops
// moving when it is told to.
const slideHTML = `<!doctype html><html><head><title>slide</title></head><body style="margin:0;height:9000px">
<div role="button" aria-label="Drawer" tabindex="0" style="position:absolute;left:300px;top:3000px;width:400px;height:200px;background:#0f0">
<input id="p" type="password" value="hunter2" style="transition:top .8s linear;position:absolute;left:100px;top:10px;width:200px;height:40px;background:#f00;border:0"></div>
<div role="button" aria-label="Tall" tabindex="0" style="position:absolute;left:300px;top:5000px;width:400px;height:2000px;background:#0f0">
<div style="position:absolute;bottom:0;width:400px;height:50px;background:#00f"></div></div>
<button style="position:absolute;top:0;left:0" onclick="var i = 0; setInterval(function () { p.style.transition = 'none'; p.style.top = (i++ % 100) + 'px'; }, 5)">Shake</button>
<script>
var p = document.getElementById("p");
addEventListener("scroll", function () { p.style.top = "150px"; });
</script></body></html>`

// colours counts the pixels of a picture that are red, a password showing, and
// blue, the foot of the tall box.
func colours(t *testing.T, data []byte) (red, blue int) {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	for y := img.Bounds().Min.Y; y < img.Bounds().Max.Y; y++ {
		for x := img.Bounds().Min.X; x < img.Bounds().Max.X; x++ {
			switch r, g, b := shade(img, x, y); {
			case r > 150 && g < 100 && b < 100:
				red++
			case b > 150 && r < 100 && g < 100:
				blue++
			}
		}
	}
	return red, blue
}

// A password field that moves while the picture is taken never shows in it, and
// a page that does not stand still gets no picture, whole or of one element.
func TestIntegrationAMovingSecretFieldNeverShows(t *testing.T) {
	e := open(t, "alpha")
	shoot := func(ref string) (proto.Screenshot, error) {
		return e.Screenshot(ctxT(t), "alpha", proto.ScreenshotRequest{Ref: ref})
	}
	goTo(t, e, "alpha", "/slide")
	drawer := refOf(t, observe(t, e, "alpha", proto.ObserveRequest{}), "button", "Drawer")
	shot, err := shoot(drawer)
	if err != nil {
		t.Fatalf("Screenshot: %v", err)
	}
	if red, _ := colours(t, shot.JPEG); red != 0 {
		t.Errorf("%d pixels of the password show", red)
	}

	goTo(t, e, "alpha", "/slide")
	obs := observe(t, e, "alpha", proto.ObserveRequest{})
	if _, err := e.Act(ctxT(t), "alpha", proto.Action{Kind: proto.ActClick, Ref: refOf(t, obs, "button", "Shake")}); err != nil {
		t.Fatal(err)
	}
	drawer = refOf(t, observe(t, e, "alpha", proto.ObserveRequest{}), "button", "Drawer")
	for _, ref := range []string{"", drawer} {
		if shot, err := shoot(ref); !isCode(err, proto.ErrBrowser) || shot.JPEG != nil {
			t.Errorf("ref %q: %d bytes and %v of a page that never stands still", ref, len(shot.JPEG), err)
		}
	}
}

// An element taller than the screen comes back in part, and says so; scrolled
// down, the rest of it does.
func TestIntegrationZoomOfATallElement(t *testing.T) {
	e := open(t, "alpha")
	goTo(t, e, "alpha", "/slide")
	shoot := func() (blue int) {
		ref := refOf(t, observe(t, e, "alpha", proto.ObserveRequest{}), "button", "Tall")
		shot, err := e.Screenshot(ctxT(t), "alpha", proto.ScreenshotRequest{Ref: ref})
		if err != nil {
			t.Fatalf("Screenshot: %v", err)
		}
		if !shot.Cut {
			t.Error("the picture of a part does not say so")
		}
		_, blue = colours(t, shot.JPEG)
		return blue
	}
	if blue := shoot(); blue != 0 {
		t.Fatalf("the foot of the box shows at once: %d pixels", blue)
	}
	for range 3 {
		if _, err := e.Act(ctxT(t), "alpha", proto.Action{Kind: proto.ActScroll, DeltaY: 600}); err != nil {
			t.Fatal(err)
		}
		if shoot() > 0 {
			return
		}
	}
	t.Error("the foot of the box never shows, however far the page is scrolled")
}
