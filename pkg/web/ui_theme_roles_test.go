package web

import (
	"regexp"
	"strings"
	"testing"
)

// Under a theme the code's colours are the theme's roles, and they come
// after GitHub's so they win; every themed rule is scoped to the theme.
func TestCodeCSSThemed(t *testing.T) {
	css := string(highlightCSS())
	const scope = ":where(:root[data-outpost]) .chroma"
	for _, want := range []string{
		scope + " { color: var(--text); background-color: transparent; }",
		scope + " .k { color: var(--text); background-color: transparent; font-weight: bold;",
		scope + " .kd { color: var(--text); background-color: transparent; font-weight: bold;",
		scope + " .s2 { color: var(--warn);",
		scope + " .c1 { color: var(--muted); background-color: transparent; font-weight: inherit; font-style: italic }",
		scope + " .mi { color: var(--ok);",
		scope + " .kc { color: var(--ok);",
		scope + " .no { color: var(--ok);",
		scope + " .err { color: var(--danger);",
		scope + " .nf { color: inherit; background-color: transparent; font-weight: bold;",
		// GitHub-dark makes these bold; under a theme they're plain.
		scope + " .o { color: inherit; background-color: transparent; font-weight: inherit; font-style: inherit }",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("code.css lacks %q", want)
		}
	}
	first := strings.Index(css, scope)
	if first < 0 {
		t.Fatal("no themed rules")
	}
	if last := strings.LastIndex(css, `[data-outpost="dark"])) .chroma`); last > first {
		t.Error("a GitHub rule follows the themed ones and would beat them")
	}
	first = strings.LastIndex(css[:first], "\n") + 1
	for _, line := range strings.Split(css[first:], "\n") {
		if line == "" {
			continue
		}
		if !strings.Contains(line, "*/ "+scope) {
			t.Errorf("themed rule outside the theme's scope: %s", line)
		}
		if strings.Contains(line, "#") {
			t.Errorf("themed rule with a colour of its own: %s", line)
		}
		if strings.Contains(line, ".chroma . {") {
			t.Errorf("rule for an empty class: %s", line)
		}
	}
}

// Without a theme the code is coloured exactly as it was: GitHub's light
// and dark styles by the device's preference, ahead of anything themed.
func TestCodeCSSUnthemedUnchanged(t *testing.T) {
	light, dark := chromaCSS("github"), chromaCSS("github-dark")
	want := "@media not all and (prefers-color-scheme: dark) {\n" +
		scopeCSS(light, `:where(:root:not([data-outpost="dark"]))`) +
		"}\n@media (prefers-color-scheme: dark) {\n" +
		scopeCSS(dark, `:where(:root:not([data-outpost="light"]))`) +
		"}\n"
	if css := string(highlightCSS()); !strings.HasPrefix(css, want) {
		t.Error("the unthemed rules changed")
	}
}

// Under a theme Soft Serve's data colours come from the theme's roles,
// urgency is a warning rather than danger, and no corner is rounder than
// the theme's own.
func TestStyleFollowsThemeRoles(t *testing.T) {
	css := lf(string(staticBody("style.css")))
	for _, want := range []string{
		"--st-progress: var(--op-warn, var(--ss-st-progress));",
		"--st-review: var(--op-ok, var(--ss-st-review));",
		"--st-done: var(--op-text-dim, var(--ss-st-done));",
		"--urgent: var(--op-warn, var(--ss-del));",
		".picon.p-urgent { color: var(--urgent); }",
		"--hunk: var(--op-text-dim, var(--ss-hunk));",
		"--add-bg: color-mix(in srgb, var(--op-ok, var(--ss-add)) 16%, var(--surface));",
		"--del-bg: color-mix(in srgb, var(--ss-del) 16%, var(--surface));",
		"--primary: var(--op-text, var(--ss-text));",
		":root[data-outpost] .site { background: var(--bg); }",
		`form:has(input[name="confirm"]:invalid) button[type="submit"].danger { background: var(--surface); border-color: var(--danger);`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css lacks %q", want)
		}
	}
	// A fixed radius is allowed only where no theme applies.
	fixed := regexp.MustCompile(`border-radius:\s*\d+(\.\d+)?(px|rem|em)`)
	for _, line := range strings.Split(css, "\n") {
		if fixed.MatchString(line) && !strings.HasPrefix(line, ":where(:root:not([data-outpost]))") {
			t.Errorf("a corner the theme can't square: %s", strings.TrimSpace(line))
		}
	}
}

// The phone's menu for the site bar's links is rendered only under a
// theme, so the pages without one are as they were.
func TestSiteMenuOnlyUnderTheme(t *testing.T) {
	f := newViewFixture(t)
	id := f.outpost.token(t, "owner", viewHost, nil)
	themed := f.do(req{path: "/", identity: id, header: map[string]string{outpostThemeHeader: "paper; mode=light"}}).Body.String()
	menu := regexp.MustCompile(`(?s)<details class="sitemenu">.*?</details>`).FindString(themed)
	if menu == "" {
		t.Fatal("no site menu under a theme")
	}
	for _, want := range []string{`aria-label="Menu"`, `href="/-/issues"`, `href="/-/me"`, `action="/.outpost/logout"`, "Sign out"} {
		if !strings.Contains(menu, want) {
			t.Errorf("site menu lacks %q", want)
		}
	}
	plain := f.do(req{path: "/", identity: id}).Body.String()
	if strings.Contains(plain, "sitemenu") {
		t.Error("site menu rendered without a theme")
	}
	if !strings.Contains(plain, "Sign out") {
		t.Error("no Sign out without a theme")
	}
}
