package tools

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestHTMLToText(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"headings by level", "<h1>Top</h1><h3>Sub</h3>text", "# Top\n\n### Sub\n\ntext"},
		{"paragraphs", "<p>one</p><p>two</p>", "one\n\ntwo"},
		{"list items", "<ul><li>a</li><li>b<li>c</ul>", "* a\n* b\n* c"},
		{"link", `see <a class="x" href="https://e.com/?a=1&amp;b=2">the <b>docs</b></a>.`, "see [the docs](https://e.com/?a=1&b=2)."},
		{"single-quoted and bare hrefs", `<a href='/x'>x</a> <A HREF=/y>y</A>`, "[x](/x) [y](/y)"},
		{"javascript link dropped", `<a href="javascript:void(0)">menu</a>ok`, "ok"},
		{"data and vbscript links dropped", `<a href="data:text/csv;base64,YSxi">csv</a><a href=" VBScript:x">run</a><a href="JavaScript:x">go</a>ok`, "ok"},
		{"scheme only at the start counts", `<a href="/p?u=data:x">p</a>`, "[p](/p?u=data:x)"},
		{"anchor without href keeps text", `<a name="top">Top</a>`, "Top"},
		{"hidden elements", "<script>var a = '</p>';</script><style>p{}</style><noscript>nojs</noscript><svg><path d='M0'/></svg>shown", "shown"},
		{"script end tag case and spacing", "<SCRIPT>x</Script >after", "after"},
		{"unclosed script hides the rest", "before<script>secret", "before"},
		{"self-closing svg hides nothing", "<svg/>after", "after"},
		{"nested asides", "a<aside>x<aside>y</aside>z</aside>b", "ab"},
		{"nested svg", "a<svg><svg><path/></svg><text>label</text></svg>b", "ab"},
		{"self-closing svg within one", "a<svg><svg/>x</svg>b", "ab"},
		{"end tags in a script and a comment do not count", "a<nav>x<script>'</nav>'</script><!-- </nav> -->y</nav>b", "ab"},
		{"an unclosed inner aside ends at the first end tag", "a<aside>x<aside>y</aside>b", "ab"},
		{"nested template in main", "<main>a<template><template>x</template>y</template>b</main>", "ab"},
		{"comment", "a<!-- <p>hidden</p> -->b", "ab"},
		{"pre block", "<pre><code>x := 1\n  y</code></pre>", "```\nx := 1\n  y\n```"},
		{"pre is not a paragraph", "<pre>code</pre>", "```\ncode\n```"},
		{"pre keeps indentation and blank lines", "<p>Run:</p>\n<pre>\n  def f(x):\r\n      if x:\n\n\n          return 1\n\tend  \n</pre>\n<p>  done  </p>",
			"Run:\n\n```\n  def f(x):\n      if x:\n\n\n          return 1\n\tend\n```\n\ndone"},
		{"pre with highlighting markup", `<pre><span class="k">if</span> x:<br>    <a href="/y">y</a>()</pre>`, "```\nif x:\n    [y](/y)()\n```"},
		{"unclosed pre is fenced to the end", "a<pre>  b\n    c", "a\n```\n  b\n    c\n```"},
		{"stray and repeated pre tags", "a</pre>b<pre> c<pre> d</pre>e</pre>f", "ab\n```\n c d\n```\nef"},
		{"empty pre", "a<pre> \n </pre>b", "a\n```\n```\nb"},
		{"link around a pre", `<a href="/x"><pre>  code</pre></a>after`, "```\n  code\n```\nafter"},
		{"link left open in a pre", `<pre>  a <a href="/x">b</pre>c</a>`, "```\n  a [b](/x)\n```\nc"},
		{"link tag is not a list item", `<link rel="x" href="y">text`, "text"},
		{"quoted > inside attribute", `<img alt="a > b">text`, "text"},
		{"apostrophe outside a value", `<p it's>text</p>`, "text"},
		{"literal less-than", "a < b && c > d", "a < b && c > d"},
		{"entities", "&lt;b&gt; &amp; &#x41; &copy;", "<b> & A ©"},
		{"br and hr", "a<br>b<br/>c<hr>d", "a\nb\nc\n---\nd"},
		{"table cells", "<table><tr><td>a</td><td>b</td></tr><tr><td>c</td></tr></table>", "a b\nc"},
		{"divs separate text", "<div>a</div><div>b</div>", "a\nb"},
		{"unterminated tag", "text<div class=", "text"},
		{"doctype and title", "<!DOCTYPE html><html><head><title>T</title></head><body>b</body></html>", "T\nb"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := htmlToText(tc.in, nil); got != tc.want {
				t.Errorf("htmlToText(%q)\n got %q\nwant %q", tc.in, got, tc.want)
			}
		})
	}
}

// Links are made absolute against the address the page came from, so the model can fetch one
// without guessing its host. A link within the page, and one with a scheme, stay as written.
func TestHTMLToTextResolvesLinks(t *testing.T) {
	base, err := url.Parse("https://docs.example.com/guide/intro/?v=2#top")
	if err != nil {
		t.Fatal(err)
	}
	for href, want := range map[string]string{
		"/docs/api#f":                "https://docs.example.com/docs/api#f",
		"setup.html":                 "https://docs.example.com/guide/intro/setup.html",
		"../other/":                  "https://docs.example.com/guide/other/",
		"?page=2":                    "https://docs.example.com/guide/intro/?page=2",
		"//cdn.example.com/a.js":     "https://cdn.example.com/a.js",
		"/a b":                       "https://docs.example.com/a%20b",
		"#section":                   "#section",
		"https://other.example/x":    "https://other.example/x",
		"mailto:someone@example.com": "mailto:someone@example.com",
		"http://[bad":                "http://[bad",
	} {
		if got := htmlToText(`<a href="`+href+`">x</a>`, base); got != "[x]("+want+")" {
			t.Errorf("href %q became %q, want [x](%s)", href, got, want)
		}
	}
	// Within <main>, the links resolve the same way.
	if got := htmlToText(`<title>T</title><main><a href="b">x</a></main>`, base); got != "T\n[x](https://docs.example.com/guide/intro/b)" {
		t.Errorf("link in <main> = %q", got)
	}
}

// A page of elements that are never closed converts in linear time: the search for a matching end
// tag, which reads to the end of the page, is not repeated for each.
func TestHTMLToTextUnclosedElementsAreFast(t *testing.T) {
	page := strings.Repeat("<aside><aside>x</aside>y", MaxFetchBodyBytes/24)
	start := time.Now()
	out := htmlToText(page, nil)
	if elapsed := time.Since(start); elapsed > 2*time.Second && !raceEnabled {
		t.Errorf("converting %d bytes took %v", len(page), elapsed)
	}
	if !strings.HasPrefix(out, "y") {
		t.Errorf("unexpected output start: %q", out[:min(len(out), 40)])
	}
}

// A large page converts in one pass; the old regex pipeline took ~0.5s for 4MB.
func TestHTMLToTextLargePageIsFast(t *testing.T) {
	block := `<div class="row"><h2 id="a">Heading</h2><p>Some <b>bold</b> text with <a href="https://example.com/x">a link</a> &amp; more.</p>` +
		`<ul><li>one</li><li>two</li></ul><!-- c --><script>console.log("x")</script></div>` + "\n"
	page := strings.Repeat(block, MaxFetchBodyBytes/len(block))
	start := time.Now()
	out := htmlToText(page, nil)
	if elapsed := time.Since(start); elapsed > 2*time.Second && !raceEnabled {
		t.Errorf("converting %d bytes took %v", len(page), elapsed)
	}
	if !strings.Contains(out, "[a link](https://example.com/x)") || strings.Contains(out, "console.log") {
		t.Errorf("unexpected output start: %q", out[:200])
	}
}
