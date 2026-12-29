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
		data, err := e.Screenshot(ctxT(t), "alpha", proto.ScreenshotRequest{Ref: refOf(t, obs, "button", name)})
		if err != nil {
			t.Fatalf("Screenshot of %s: %v", name, err)
		}
		img, err := jpeg.Decode(bytes.NewReader(data))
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
