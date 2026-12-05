package web

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// Behind the gateway every page, signed in or not and with or without a
// theme, carries the hidden way home and the script that reveals it from
// /.outpost/frame.json (outpost-service-spec.md §18). Without the gateway
// there's no portal, so neither is there.
func TestFrameHomeLink(t *testing.T) {
	f := newViewFixture(t)
	id := f.outpost.token(t, "owner", viewHost, nil)
	const home = `<a class="home" hidden data-frame-home>`
	for name, body := range map[string]string{
		"signed in, themed": f.do(req{path: "/", identity: id, header: map[string]string{outpostThemeHeader: "paper; mode=light"}}).Body.String(),
		"signed in":         f.do(req{path: "/", identity: id}).Body.String(),
		"anonymous":         f.do(req{path: "/"}).Body.String(),
		"error page":        f.do(req{path: "/ghost"}).Body.String(),
	} {
		at, brand := strings.Index(body, home), strings.Index(body, `<a class="brand"`)
		if at < 0 || brand < 0 || at > brand {
			t.Errorf("%s: home link at %d, brand at %d; want it first in the bar", name, at, brand)
		}
		if !strings.Contains(body, `/-/static/frame.js?v=`) {
			t.Errorf("%s: frame.js not loaded", name)
		}
	}
	signedIn := f.do(req{path: "/", identity: id}).Body.String()
	if !strings.Contains(signedIn, `action="/.outpost/logout" data-frame-signout>`) {
		t.Error("Sign out isn't marked for frame.js")
	}

	bare := &viewFixture{ctx: f.ctx, be: f.be, handler: newRouter(f.ctx, nil)}
	body := bare.do(req{path: "/"}).Body.String()
	if strings.Contains(body, "data-frame-home") || strings.Contains(body, "frame.js") {
		t.Error("the way home is rendered without a gateway")
	}

	w := f.do(req{path: "/-/static/frame.js"})
	js := w.Body.String()
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") {
		t.Fatalf("frame.js: %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	for _, want := range []string{`fetch("/.outpost/frame.json"`, `credentials: "same-origin"`, "home.hidden = false", "to.origin !== location.origin"} {
		if !strings.Contains(js, want) {
			t.Errorf("frame.js lacks %s", want)
		}
	}
}

// The borders, shadows, focus ring, motion and icons follow the theme's
// newer tokens, each falling back to what Soft Serve draws without one.
func TestOutpostThemeEdgesMotionIcons(t *testing.T) {
	css := lf(string(staticBody("style.css")))
	for _, decl := range []string{
		`--rule-w: var(--op-border-width, 1px);`,
		`--edge: max(var(--op-border-width, 1px), 1px);`,
		`--raise: var(--op-shadow-1, none);`,
		`--float: var(--op-surface-raised, var(--surface));`,
		`--focus-w: var(--op-focus-width, 2px);`,
		`outline: var(--focus-w) solid var(--focus);
  outline-offset: var(--op-focus-offset, 2px);`,
		`box-shadow: var(--op-shadow-2, 0 10px 28px rgb(0 0 0 / 0.14), 0 2px 6px rgb(0 0 0 / 0.06));`,
		`.toast { animation: toast-in var(--op-duration, 180ms) var(--op-ease, cubic-bezier(0.16, 1, 0.3, 1)); }`,
		`transition: transform var(--op-duration-fast, .15s) var(--op-ease, cubic-bezier(.2, .8, .2, 1));`,
		`--ic-m: var(--op-icon-size, 14px);`,
		`--ic-stroke: calc(var(--op-icon-stroke, 2.25) * 16 / 24);`,
		`stroke-linejoin: var(--op-icon-join, round); stroke-linecap: var(--op-icon-cap, round);`,
	} {
		if !strings.Contains(css, decl) {
			t.Errorf("style.css lacks %s", decl)
		}
	}
	// TestOutpostThemeTokens's pattern stops at a digit, so it never sees
	// the numbered shadows; every read of them carries a fallback here.
	for _, m := range regexp.MustCompile(`var\(--op-shadow-[0-9a-z-]*\s*([,)])`).FindAllStringSubmatch(css, -1) {
		if m[1] != "," {
			t.Errorf("%s has no fallback", m[0])
		}
	}
	// Fields and buttons keep an edge however thin the theme's rules are.
	for _, m := range regexp.MustCompile(`border: [^;]+ solid var\(--(field-border|primary)\)`).FindAllString(css, -1) {
		if !strings.HasPrefix(m, "border: var(--edge) solid") {
			t.Errorf("a control's edge could vanish: %s", m)
		}
	}
	// Every floating layer but the toast, which keeps its good-news wash,
	// sits on the raised surface.
	for _, m := range regexp.MustCompile(`(?s)\n([^\n{]+)\{[^}]*box-shadow: var\(--op-shadow-2[^}]*\}`).FindAllStringSubmatch(css, -1) {
		if !strings.Contains(m[0], "background: var(--float)") && !strings.HasPrefix(m[1], ".toast") {
			t.Errorf("a floating layer off the raised surface: %s", strings.TrimSpace(m[1]))
		}
	}
	// Motion other than the theme's durations stops for reduced motion.
	if strings.Contains(css, "@keyframes") && !strings.Contains(css, "@media (prefers-reduced-motion: no-preference) { .toast { animation:") {
		t.Error("a keyframe animation runs under reduced motion")
	}
	if strings.Contains(css, "scroll-behavior: smooth") {
		t.Error("smooth scrolling ignores reduced motion")
	}
}

// No template draws an arrow as a character: icons are SVG in currentColor.
func TestNoGlyphArrowIcons(t *testing.T) {
	for _, name := range []string{"layout.html", "pages.html"} {
		b, err := uiFS.ReadFile("ui_templates/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if regexp.MustCompile(`>← |→</a>`).Match(b) {
			t.Errorf("%s draws an arrow glyph as an icon", name)
		}
	}
}

// By touch the site bar has no vertical padding, so the way home must not
// keep the negative margins that reach into it, or it hangs past the bar.
func TestFrameHomeStaysInBarByTouch(t *testing.T) {
	css := lf(string(staticBody("style.css")))
	at := strings.Index(css, ".site { padding-block: 0; }")
	if at < 0 {
		t.Fatal("style.css no longer drops the site bar's padding by touch")
	}
	if !strings.Contains(css[at:], ".site .home { margin-block: 0; }") {
		t.Error("by touch, the way home keeps margins that reach past the site bar")
	}
}
