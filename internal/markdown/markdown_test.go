package markdown

import (
	"strings"
	"testing"
)

func TestFromHTML(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"empty", "", ""},
		{"inline", `<p>One <b>two</b>   <em>three</em><br>four</p>`, "One two three\nfour"},
		{"link without text", `<p>a <a href="/x"><img src="i.png"></a> b</p>`, "a b"},
		{"link without address", `<a>plain</a> <a href="javascript:void(0)">js</a> <a href="#top">top</a>`, "plain js top"},
		{"link brackets", `<a href="https://a.example/x_(y)">a [b]</a>`, `[a \[b\]](https://a.example/x_%28y%29)`},
		{"hidden parts", `<p>shown</p><template><p>tpl</p></template><noscript>ns</noscript><svg><text>svg</text></svg>`, "shown"},
		{"heading levels", `<h4>a</h4><h6>b</h6>`, "#### a\n\n###### b"},
		{"empty heading", `<h2> </h2><p>x</p>`, "x"},
		{"blockquote and rule", `<blockquote>said</blockquote><hr><div>after</div>`, "said\n\nafter"},
		{"table without header", `<table><tr><td>a</td><td>b</td></tr><tr><td>c</td></tr></table>`, "| a | b |\n| --- | --- |\n| c |"},
		{"ordered start", `<ol><li>a</li><li>b<ol><li>c</li></ol></li></ol>`, "1. a\n2. b\n  1. c"},
		{"hidden by the page", `<p>shown</p><div hidden>attr</div>` +
			`<span style="display: none">style</span><p style="VISIBILITY:hidden">vis</p>`, "shown"},
		// A modal sets aria-hidden on the page behind it, which a person
		// still sees: it is read like the rest.
		{"behind a modal", `<div id="app" aria-hidden="true"><p>Cheap flights</p></div>` +
			`<div role="dialog"><p>We use cookies</p></div>`, "Cheap flights\n\nWe use cookies"},
	} {
		got, err := FromHTML(tc.in, nil)
		if err != nil || got != tc.want {
			t.Errorf("%s: %q (%v), want %q", tc.name, got, err, tc.want)
		}
	}
}

// TestFromHTMLRefusesADocumentTooDeep: the parser's limit is an error, not an
// empty page.
func TestFromHTMLRefusesADocumentTooDeep(t *testing.T) {
	doc := strings.Repeat("<div>", 600) + "deep" + strings.Repeat("</div>", 600)
	if got, err := FromHTML(doc, nil); err == nil {
		t.Errorf("a document 600 deep gave %q and no error", got)
	}
}
