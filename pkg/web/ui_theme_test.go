package web

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/matryer/is"
)

const themeLink = `<link rel="stylesheet" href="/.outpost/theme.css">`

// Behind the gateway the pages link Outpost's theme ahead of style.css, so
// style.css's var(--op-*) can read it, and carry the mode the gateway names.
func TestOutpostThemeLinked(t *testing.T) {
	f := newViewFixture(t)
	for _, tc := range []struct{ header, mode, scheme string }{
		{"paper; mode=auto", "auto", "light dark"},
		{"paper; mode=dark", "dark", "dark"},
		{"paper;mode=LIGHT", "light", "light"},
		{"paper", "auto", "light dark"},
		{"paper; mode=sepia", "auto", "light dark"},
	} {
		for _, path := range []string{"/", "/ghost"} { // a page, and an error page
			body := f.do(req{path: path, header: map[string]string{outpostThemeHeader: tc.header}}).Body.String()
			at, own := strings.Index(body, themeLink), strings.Index(body, `/-/static/style.css`)
			if at < 0 || own < 0 || at > own {
				t.Errorf("%s, %q: theme link at %d, style.css at %d; want the theme first", path, tc.header, at, own)
			}
			if !strings.Contains(body, `<html lang="en" data-outpost="`+tc.mode+`">`) {
				t.Errorf("%s, %q: want data-outpost=%q", path, tc.header, tc.mode)
			}
			if !strings.Contains(body, `<meta name="color-scheme" content="`+tc.scheme+`">`) {
				t.Errorf("%s, %q: want color-scheme %q", path, tc.header, tc.scheme)
			}
			if strings.Contains(body, `name="theme-color"`) {
				t.Errorf("%s, %q: Soft Serve's own theme-color would contradict the theme", path, tc.header)
			}
		}
	}
}

// Without the gateway nothing serves the theme, and a client can't ask for
// one: the pages are exactly as they were. With a gateway too old to send
// the header, there is no theme to link either.
func TestOutpostThemeNotLinked(t *testing.T) {
	is := is.New(t)
	f := newViewFixture(t)
	bare := &viewFixture{ctx: f.ctx, be: f.be, handler: newRouter(f.ctx, nil)}
	for _, body := range []string{
		bare.do(req{path: "/", header: map[string]string{outpostThemeHeader: "paper; mode=dark"}}).Body.String(),
		f.do(req{path: "/"}).Body.String(),
	} {
		is.True(!strings.Contains(body, themeLink))
		is.True(!strings.Contains(body, "data-outpost"))
		is.True(strings.Contains(body, `<html lang="en">`))
		is.True(strings.Contains(body, `<meta name="color-scheme" content="light dark">`))
		is.True(strings.Contains(body, `<meta name="theme-color" content="#ffffff" media="(prefers-color-scheme: light)">`))
	}
}

// The code's colours follow a fixed theme too, and without one weigh and
// apply as they did, by the device's preference.
func TestCodeCSSFollowsFixedTheme(t *testing.T) {
	is := is.New(t)
	f := newViewFixture(t)
	w := f.do(req{path: "/-/static/code.css"})
	is.Equal(w.Code, http.StatusOK)
	css := lf(w.Body.String())
	for _, scope := range []string{
		`:where(:root:not([data-outpost="dark"])) .chroma .k {`,
		`:where(:root:not([data-outpost="light"])) .chroma .k {`,
		`:where(:root[data-outpost="light"]) .chroma .k {`,
		`:where(:root[data-outpost="dark"]) .chroma .k {`,
	} {
		is.True(strings.Contains(css, scope))
	}
	// Every rule is scoped.
	for _, line := range strings.Split(css, "\n") {
		if strings.HasPrefix(line, "/*") && !strings.Contains(line, "*/ :where(:root") {
			t.Errorf("unscoped rule: %s", line)
		}
	}
}

// Every --op-* token style.css reads is one the Outpost service spec
// defines ("Using the Outpost theme"), and every read carries a fallback,
// since the theme is absent whenever the gateway is off.
func TestOutpostThemeTokens(t *testing.T) {
	raw := lf(string(staticBody("style.css")))
	known := map[string]bool{}
	for _, k := range strings.Fields(`bg surface surface-raised rule text text-press text-dim field-edge layer-edge
		accent on-accent focus focus-core danger danger-plate on-danger danger-ink ok warn
		font-sans font-mono radius radius-pill
		text-base text-sm text-lg text-xl text-2xl text-ratio leading weight-strong space control-height density
		border-width shadow-1 shadow-2 overlay focus-width focus-offset duration-fast duration ease icon-size icon-stroke icon-join icon-cap`) {
		known[k] = true
	}
	uses := regexp.MustCompile(`var\(--op-([a-z-]+)\s*([,)])`).FindAllStringSubmatch(raw, -1)
	if len(uses) == 0 {
		t.Fatal("style.css reads no --op-* token")
	}
	for _, m := range uses {
		if !known[m[1]] {
			t.Errorf("--op-%s is not an Outpost theme token", m[1])
		}
		if m[2] != "," {
			t.Errorf("var(--op-%s) has no fallback", m[1])
		}
	}
	// The focus colour is for focus alone: rings, nothing else.
	for _, line := range strings.Split(raw, "\n") {
		if strings.Contains(line, "var(--focus)") && !strings.Contains(line, "outline") {
			t.Errorf("--focus used for something other than a focus ring: %s", strings.TrimSpace(line))
		}
	}
}

// lf undoes a Windows checkout's CRLF line endings, so the theme tests can
// look for lines and blocks the same way on every platform.
func lf(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }
