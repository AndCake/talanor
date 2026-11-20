package mail

import (
	"strings"
	"testing"

	xhtml "golang.org/x/net/html"
)

func TestSanitizeHTML(t *testing.T) {
	src := `<!doctype html><html><head>
<meta http-equiv="refresh" content="0;url=https://evil.test/r">
<meta name="referrer" content="unsafe-url">
<link rel="dns-prefetch" href="//dns.evil.test"><link rel="stylesheet" href="https://evil.test/s.css">
<link rel="prefetch" href="https://evil.test/p"><base href="https://evil.test/">
<title>Hi</title><style>p{color:red}</style></head>
<body bgcolor="#eee" onload="x()">
<noscript><meta http-equiv="refresh" content="0;url=https://evil.test/ns"><p>kept from noscript</p></noscript>
<p onclick="x()" style="color:blue">Hello <b>world</b></p>
<a href="https://ok.test/x" target="_self" ping="https://evil.test/ping" rel="opener">ok link</a>
<a href="mailto:a@b.test">mail</a> <a href="#sec">jump</a>
<a href="javascript:alert(1)">js</a> <a href="java&#9;script:alert(1)">js2</a> <a href="data:text/html,x">data</a>
<a href="https://ok.test/2" download>dl</a>
<iframe src="https://evil.test/f"></iframe><iframe srcdoc="<meta http-equiv=refresh content=0;url=https://evil.test/sd>"></iframe>
<object data="https://evil.test/o"></object><embed src="https://evil.test/e"><portal src="https://evil.test/portal"></portal>
<form action="https://evil.test/f"><button formaction="https://evil.test/b" formtarget="_top">b</button></form>
<input autofocus>
<svg><a href="https://ok.test/svg"><text>svg</text></a><a href="javascript:x()"><text>svgjs</text></a>
<use href="https://evil.test/u.svg#x"/><use href="#local"/>
<animate attributeName="href" to="javascript:x()"/><set attributeName="href" to="https://evil.test/set"/>
<style>&lt;/style&gt;&lt;meta http-equiv=refresh content=0;url=https://evil.test/svgstyle&gt;</style>
<foreignObject><meta http-equiv="refresh" content="0;url=https://evil.test/fo"></foreignObject></svg>
<math href="https://evil.test/math"><mi href="https://evil.test/mi">x</mi></math>
<xmp></xmp><plaintext><meta http-equiv="refresh" content="0;url=https://evil.test/pt">`

	out := sanitizeHTML(src, "body{margin:0}")
	for _, bad := range []string{"evil.test", "javascript", "onload", "onclick", "<iframe", "<object", "<embed",
		"<portal", "autofocus", "<title", "<animate", "<set", "download", `target="_self"`, `rel="opener"`, "<plaintext", "<xmp"} {
		if strings.Contains(strings.ToLower(out), bad) && bad != "evil.test" {
			t.Errorf("output contains %q", bad)
		}
	}
	// evil.test may only appear as escaped text (the <plaintext> and svg
	// <style> contents), never in a tag or attribute: checked by parsing.
	for _, want := range []string{"kept from noscript", "Hello <b>world</b>", `style="color:blue"`, `bgcolor="#eee"`,
		`<a href="https://ok.test/x" target="_blank" rel="noopener noreferrer">`, `<a href="mailto:a@b.test" target="_blank"`,
		`<a href="#sec">jump</a>`, `<use href="#local">`, "<style>p{color:red}</style>",
		`<meta charset="utf-8"/><base target="_blank"/><style>body{margin:0}</style>`} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	// Parse the output again as the browser would (with and without
	// scripting) and look for anything that loads or navigates.
	for _, scripting := range []bool{false, true} {
		doc, err := xhtml.ParseWithOptions(strings.NewReader(out), xhtml.ParseOptionEnableScripting(scripting))
		if err != nil {
			t.Fatal(err)
		}
		metas, bases := 0, 0
		var walk func(n *xhtml.Node)
		walk = func(n *xhtml.Node) {
			if n.Type == xhtml.ElementNode {
				name := strings.ToLower(n.Data)
				switch name {
				case "meta":
					metas++
				case "base":
					bases++
				case "link", "script", "iframe", "object", "embed", "frame", "portal", "animate", "set":
					t.Errorf("scripting=%v: <%s> after parsing again", scripting, name)
				}
				for _, a := range n.Attr {
					k, v := strings.ToLower(a.Key), strings.ToLower(a.Val)
					if strings.HasPrefix(k, "on") || k == "ping" || k == "srcdoc" || k == "http-equiv" ||
						strings.Contains(v, "evil.test") || strings.Contains(v, "javascript") {
						t.Errorf("scripting=%v: <%s %s=%q> after parsing again", scripting, name, a.Key, a.Val)
					}
				}
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
		walk(doc)
		if metas != 1 || bases != 1 {
			t.Errorf("scripting=%v: %d meta and %d base elements, want only ours", scripting, metas, bases)
		}
	}
}

func TestSanitizeHTMLFragment(t *testing.T) {
	// Most mail is a fragment without <html>/<head>: the head is ours anyway.
	out := sanitizeHTML(`<div>Hi <img src="cid:x"></div>`, "")
	if !strings.HasPrefix(out, `<!doctype html><html><head><meta charset="utf-8"/><base target="_blank"/><style></style></head><body><div>Hi <img src="cid:x"/></div>`) {
		t.Errorf("fragment: %s", out)
	}
}
