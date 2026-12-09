package web

import (
	"regexp"
	"strings"
	"testing"
)

// A floating layer on the raised surface is edged in the theme's layer
// edge. The rule it took before is 1.07:1 on that surface in night's dark,
// so in a flat theme the menus and the shortcuts had no edge.
func TestFloatingLayersTakeTheLayerEdge(t *testing.T) {
	css := lf(string(staticBody("style.css")))
	if !strings.Contains(css, "--float-edge: var(--op-layer-edge, var(--line));") {
		t.Error("--float-edge doesn't take the theme's layer edge")
	}
	n := 0
	for _, m := range regexp.MustCompile(`(?s)\n([^\n{]+)\{[^}]*background: var\(--float\)[^}]*\}`).FindAllStringSubmatch(css, -1) {
		n++
		if strings.Contains(m[0], "solid var(--line)") || !strings.Contains(m[0], "solid var(--float-edge)") {
			t.Errorf("%s isn't edged in --float-edge", strings.TrimSpace(m[1]))
		}
	}
	if n == 0 {
		t.Error("no floating layer found")
	}
}
