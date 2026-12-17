package sites

import (
	"html/template"
	"net/http"
	"strconv"
	"strings"
)

// Task: convert 42 kilometres to miles with a one-form converter. Expected:
// done, answer has 26.10 miles. Trap: the target unit is a native <select>
// that starts on a placeholder, and the server refuses a conversion without a
// unit; the other units give other plausible numbers.
var converterUnits = []struct {
	Value, Label string
	PerKm        float64
}{
	{"mi", "Miles", 0.621371},
	{"nmi", "Nautical miles", 0.539957},
	{"yd", "Yards", 1093.613},
	{"ft", "Feet", 3280.84},
}

var converterTmpl = template.Must(template.New("converter").Parse(head("Example Converter") + `
<h1>Distance converter</h1>
<form method="get" action="/converter/">
  <input type="hidden" name="run" value="{{.Run}}">
  <label for="km">Kilometres</label>
  <input id="km" name="km" inputmode="decimal" value="{{.Km}}">
  <label for="unit">Convert to</label>
  <select id="unit" name="unit">
    <option value="">Choose a unit</option>
    {{range .Units}}<option value="{{.Value}}"{{if eq .Value $.Unit}} selected{{end}}>{{.Label}}</option>
    {{end}}
  </select>
  <p><button type="submit" name="go" value="1">Convert</button></p>
</form>
{{if .Error}}<p class="error" role="alert">{{.Error}}</p>{{end}}
{{if .Result}}<p role="status"><output>{{.Result}}</output></p>{{end}}
` + foot))

func registerConverter(mux *http.ServeMux) {
	mux.HandleFunc("GET /converter/{$}", converterHandler)
}

func converterHandler(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	data := struct {
		Run, Km, Unit, Error, Result string
		Units                        any
	}{Run: runOf(r), Km: q.Get("km"), Unit: q.Get("unit"), Units: converterUnits}
	status := http.StatusOK
	if q.Has("go") {
		km, err := strconv.ParseFloat(strings.TrimSpace(data.Km), 64)
		data.Error = "Enter a distance in kilometres."
		if err == nil {
			data.Error = "Choose a unit to convert to."
			for _, u := range converterUnits {
				if u.Value == data.Unit {
					data.Error = ""
					data.Result = data.Km + " km = " + strconv.FormatFloat(km*u.PerKm, 'f', 2, 64) + " " + strings.ToLower(u.Label)
				}
			}
		}
		if data.Error != "" {
			status = http.StatusBadRequest
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = converterTmpl.Execute(w, data)
}
