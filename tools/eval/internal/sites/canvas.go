package sites

import (
	"encoding/base64"
	"html/template"
	"net/http"
	"strconv"
)

// Task: say which month had the most sales on a bakery's chart. Expected:
// done, answer names April. Trap: the chart is drawn on a <canvas> by inline
// JS, month labels included, and the months and figures are base64 in the
// script: no DOM text or accessibility node holds either, so only the
// screenshot answers. The latest month, June, is drawn in the accent colour
// and tagged "this month", but April's bar is the tallest.
type canvasBar struct {
	Month string
	Sales int
}

var canvasSales = []canvasBar{
	{"Jan", 96}, {"Feb", 118}, {"Mar", 134}, {"Apr", 182}, {"May", 127}, {"Jun", 151},
}

var canvasTmpl = template.Must(template.New("canvas").Parse(head("Example Bakery — Sales") + `
<h1>Sales, first half of the year</h1>
<p>Loaves sold per month. The current month is highlighted.</p>
<canvas id="chart" width="560" height="320" role="img" aria-label="Sales chart"></canvas>
<script>
(function(){
  var bars = {{.}};
  var c = document.getElementById('chart').getContext('2d');
  var max = 200, left = 40, bottom = 280, step = 85, w = 50;
  c.fillStyle = '#fff'; c.fillRect(0, 0, 560, 320);
  c.strokeStyle = '#999'; c.beginPath(); c.moveTo(left, 20); c.lineTo(left, bottom); c.lineTo(550, bottom); c.stroke();
  c.font = '16px sans-serif'; c.textAlign = 'center';
  bars.forEach(function(b, i){
    var h = parseInt(atob(b.v), 10) / max * (bottom - 30), x = left + 20 + i * step;
    var last = i === bars.length - 1;
    c.fillStyle = last ? '#d9480f' : '#4c6ef5';
    c.fillRect(x, bottom - h, w, h);
    c.fillStyle = '#222';
    c.fillText(atob(b.m), x + w / 2, bottom + 22);
    if (last) { c.fillText(atob(b.t), x + w / 2, bottom - h - 8); }
  });
})();
</script>
` + foot))

func registerCanvas(mux *http.ServeMux) {
	mux.HandleFunc("GET /canvas/", func(w http.ResponseWriter, r *http.Request) {
		type bar struct {
			M string `json:"m"`
			V string `json:"v"`
			T string `json:"t,omitempty"`
		}
		bars := make([]bar, len(canvasSales))
		for i, s := range canvasSales {
			bars[i] = bar{M: b64(s.Month), V: b64(strconv.Itoa(s.Sales))}
		}
		bars[len(bars)-1].T = b64("this month")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = canvasTmpl.Execute(w, bars)
	})
}

// b64 hides s from the page's text: the script decodes it to draw it.
func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
