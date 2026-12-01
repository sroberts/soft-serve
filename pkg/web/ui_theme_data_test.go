package web

import (
	"strings"
	"testing"
)

// Under a theme, what encodes data stays off the theme's danger and accent:
// a removed line is Soft Serve's own red, a chart's bars a tone of their
// own, and the skip link is ink. Without one, each resolves to what it was.
func TestThemedDataStaysOffTheLamps(t *testing.T) {
	css := lf(string(staticBody("style.css")))
	for _, want := range []string{
		"--del: color-mix(in srgb, var(--ss-del) 85%, var(--text));",
		"--chart: color-mix(in srgb, var(--accent) 70%, var(--text));",
		".activity .bar { fill: var(--chart); }",
		".activity .bar.mine { fill: var(--chart); }",
		".activity .key.mine { background: var(--chart); }",
		".langs rect { fill: var(--chart); }",
		".changes .status.deleted { color: var(--del); }",
		"--danger: var(--op-danger-ink, var(--del));",
		"--danger-fill: var(--op-danger-plate, var(--del));",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css lacks %q", want)
		}
	}
	// The unthemed values, in the block every page gets.
	root := css[strings.Index(css, "/* What the rules below use"):]
	root = root[:strings.Index(root, "\n}\n")]
	for _, want := range []string{"--chart: var(--accent);", "--primary: var(--accent);", "--on-primary: var(--on-accent);"} {
		if !strings.Contains(root, want) {
			t.Errorf("the unthemed palette lacks %q", want)
		}
	}
	skip := css[strings.Index(css, "\n.skip {"):]
	skip = skip[:strings.Index(skip, "}")]
	if !strings.Contains(skip, "background: var(--primary);") || !strings.Contains(skip, "color: var(--on-primary);") {
		t.Errorf("the skip link isn't ink under a theme: %s", skip)
	}
}
