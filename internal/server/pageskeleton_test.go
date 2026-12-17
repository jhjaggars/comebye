package server

import (
	"reflect"
	"strings"
	"testing"
)

func TestMakeSkeletonHTML(t *testing.T) {
	doc := `<!doctype html><html><head><title>Storage request quotas</title><style>p{color:red}</style>
<script>var lead = "script text is never a lead, even when it is long enough to be one";</script></head>
<body><h1>Storage request quotas</h1><p class="muted">Short label</p>
<div class="hero"><p>Research: adding a portable storage request to the sandbox template, and how Kubernetes quotas and limits would block it.</p></div>
<h2>Error reporting today (reproduced)</h2><p>Second paragraph that must not replace the lead of the page.</p>
<h2>Storage <em>request</em> without driver_config</h2><h3>Drafts</h3><h2>Four</h2><h2>Five is one too many</h2>
<table><tr><td>x</td></tr></table><pre>code</pre><svg><text>label inside an svg is not text</text></svg>
<pre class="mermaid">graph TD; A-->B</pre></body></html>`
	got := makeSkeleton("html", []byte(doc))
	want := pageSkeleton{V: skelVersion,
		Lead:  "Research: adding a portable storage request to the sandbox template, and how Kubernetes quotas and limits would block it.",
		Heads: []string{"Error reporting today (reproduced)", "Storage request without driver_config", "Drafts", "Four"},
		Flags: []string{"diagram", "table", "code"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
}

func TestMakeSkeletonHTMLEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name, kind, body string
		lead             string
		heads            []string
		flags            []string
	}{
		{"a fragment with no head or body", "html", `<h2>Only a heading</h2><p>A fragment still has a first paragraph worth showing here.</p>`,
			"A fragment still has a first paragraph worth showing here.", []string{"Only a heading"}, nil},
		{"broken markup is read as far as it goes", "html", `<body><p>Unclosed paragraph that is long enough to count as the page's lead <b>bold <i>never closed`,
			"Unclosed paragraph that is long enough to count as the page's lead bold never closed", nil, nil},
		{"text outside a paragraph is the fallback lead", "html", `<body><div>Only loose text in a div that is long enough to stand as a lead line.</div></body>`,
			"Only loose text in a div that is long enough to stand as a lead line.", nil, nil},
		{"an image and a canvas are flags", "html", `<body><img src="data:image/png;base64,AAAA"><canvas id=c></canvas></body>`, "", nil, []string{"chart", "image"}},
		{"an unclosed head does not hide the page", "html", `<head><title>T</title><body><p>The body began without the head ever being closed, so this counts.</p>`,
			"The body began without the head ever being closed, so this counts.", nil, nil},
		{"markup in text is text, not markup", "html", `<p>&lt;img src=x onerror=alert(1)&gt; is quoted here as text, which is long enough to lead.</p>`,
			"<img src=x onerror=alert(1)> is quoted here as text, which is long enough to lead.", nil, nil},
		{"empty", "html", ``, "", nil, nil},
		{"markdown", "md", "# Title\n\nThe first paragraph of the note, with a [link](http://x) and **bold** text.\nSecond line of it.\n\n## Findings\n\n| a | b |\n|---|---|\n\n```go\nx := 1\n## not a heading\n```\n\n### Next steps\n\n![shot](data:image/png;base64,AA)\n",
			"The first paragraph of the note, with a link and bold text. Second line of it.", []string{"Findings", "Next steps"}, []string{"image", "table", "code"}},
		{"markdown with mermaid", "md", "# T\n\n```mermaid\ngraph TD\n```\n", "", nil, []string{"diagram"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := makeSkeleton(tc.kind, []byte(tc.body))
			if got.Lead != tc.lead || !reflect.DeepEqual(got.Heads, tc.heads) || !reflect.DeepEqual(got.Flags, tc.flags) {
				t.Fatalf("got %+v\nwant lead %q heads %q flags %q", got, tc.lead, tc.heads, tc.flags)
			}
		})
	}
}

func TestMakeSkeletonIsBounded(t *testing.T) {
	// 5 MiB of one long paragraph and 100000 headings: the result stays small and the walk stays fast.
	big := "<p>" + strings.Repeat("word ", 1<<20) + "</p>" + strings.Repeat("<h2>h</h2>", 100000)
	got := makeSkeleton("html", []byte(big))
	if n := len([]rune(got.Lead)); n > skelLeadMax+1 || len(got.Heads) > skelHeads {
		t.Fatalf("lead %d runes, %d heads", n, len(got.Heads))
	}
	// Control characters and invalid UTF-8 never reach the app.
	got = makeSkeleton("html", []byte("<p>"+"bell\x07 and \x00 nul and bad \xff\xfe bytes, long enough to be a lead paragraph.</p>"))
	if strings.ContainsAny(got.Lead, "\x07\x00\xff") || got.Lead == "" {
		t.Fatalf("lead %q", got.Lead)
	}
}
