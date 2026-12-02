package web

import (
	"regexp"
	"strings"
	"testing"
)

// Soft Serve's type roles, spacing and control height read the theme's
// sizes (outpost-service-spec.md §18), each falling back to the size it had
// before, so without a theme the pages are exactly as they were.
func TestOutpostThemeSizesFallBack(t *testing.T) {
	css := lf(string(staticBody("style.css")))
	for _, decl := range []string{
		`--text-micro: max(0.75rem, calc(var(--op-text-base, 0.9375rem) * 0.8));`,
		`--text-meta: var(--op-text-sm, 0.8125rem);`,
		`--text-ui: calc(var(--op-text-base, 0.9375rem) * 14 / 15);`,
		`--text-body: var(--op-text-base, 0.9375rem);`,
		`--text-lead: var(--op-text-lg, 1rem);`,
		`--text-heading: var(--op-text-xl, 1.125rem);`,
		`--text-title: calc((var(--op-text-xl, 1.125rem) + var(--op-text-2xl, 1.375rem)) / 2);`,
		`--text-display: var(--op-text-2xl, 1.375rem);`,
		`--leading: var(--op-leading, 1.55);`,
		`--weight-strong: var(--op-weight-strong, 600);`,
		`--space: var(--op-space, 0.5rem);`,
		`--control-height: var(--op-control-height, 2.375rem);`,
		`font: var(--text-body)/var(--leading) var(--sans);`,
	} {
		if !strings.Contains(css, decl) {
			t.Errorf("style.css lacks %s", decl)
		}
	}
}

// The theme's sizes are in rem, so a viewer's larger default font enlarges
// the pages; nothing may pin the root's size and undo that.
func TestNoFixedRootFontSize(t *testing.T) {
	css := lf(string(staticBody("style.css")))
	for _, m := range regexp.MustCompile(`(?m)^\s*(?:html|:root)[^{]*\{[^}]*\}`).FindAllString(css, -1) {
		if strings.Contains(m, "font-size") || strings.Contains(m, "font:") {
			t.Errorf("the root's font size is set: %s", strings.TrimSpace(m))
		}
	}
}

// By touch every control stays a 44px target, however small the theme's
// control height is.
func TestThemeControlHeightKeepsTouchFloor(t *testing.T) {
	css := lf(string(staticBody("style.css")))
	floor := `max(var(--op-control-height, 2.75rem), 2.75rem)`
	for _, sel := range []string{`button[type="submit"]:not(.link) { min-height: `, `a.button { display: inline-flex; align-items: center; min-height: `, `select { height: `} {
		if !strings.Contains(css, sel+floor) {
			t.Errorf("under (pointer: coarse), %q... should be at least 44px: %s", sel, floor)
		}
	}
}
