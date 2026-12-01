package web

import (
	"bytes"
	"fmt"
	"html/template"
	"net/url"
	gopath "path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/alecthomas/chroma/v2"
	chromahtml "github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"
	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Rendering repository content for the web pages. Everything in a repository
// is untrusted: Markdown is rendered and then sanitized, and code is
// highlighted from escaped tokens.

// maxHighlightBytes is the largest file the file page highlights; bigger
// text is shown plain.
const maxHighlightBytes = 256 << 10

// linkTarget says where a relative link in a README points.
type linkTarget func(p string, image bool) string

// renderMarkdown renders a README at dir in the repository. Relative links
// and images are pointed at the file pages and the raw endpoint.
func renderMarkdown(src, dir string, target linkTarget) template.HTML {
	resolve := func(dest string, image bool) string {
		u, err := url.Parse(dest)
		if err != nil || u.Scheme != "" || u.Host != "" || u.Path == "" || strings.HasPrefix(dest, "/") || strings.HasPrefix(dest, "#") {
			return dest
		}
		p := gopath.Join(dir, u.Path)
		if strings.HasPrefix(p, "..") {
			return dest
		}
		out := target(p, image)
		if u.Fragment != "" {
			out += "#" + u.Fragment
		}
		return out
	}

	md := goldmark.New(
		goldmark.WithExtensions(extension.GFM),
		goldmark.WithParserOptions(
			parser.WithAutoHeadingID(),
			parser.WithASTTransformers(util.Prioritized(linkRewriter(resolve), 100)),
		),
		// Raw HTML is common in READMEs; the sanitizer below decides what
		// of it survives.
		goldmark.WithRendererOptions(html.WithUnsafe()),
	)
	var buf bytes.Buffer
	if err := md.Convert([]byte(src), &buf); err != nil {
		return template.HTML(template.HTMLEscapeString(src)) //nolint:gosec // escaped
	}

	policy := bluemonday.UGCPolicy()
	policy.AllowAttrs("id").OnElements("h1", "h2", "h3", "h4", "h5", "h6")
	policy.AllowAttrs("align").OnElements("p", "div", "img", "td", "th")
	policy.RequireNoReferrerOnLinks(true)
	policy.AddTargetBlankToFullyQualifiedLinks(true)
	// Images written as raw HTML aren't in the Markdown tree, so their
	// relative sources are rewritten here.
	policy.RewriteSrc(func(u *url.URL) {
		if u.Scheme == "" && u.Host == "" && u.Path != "" && !strings.HasPrefix(u.Path, "/") {
			if nu, err := url.Parse(resolve(u.String(), true)); err == nil {
				*u = *nu
			}
		}
	})
	return template.HTML(fitPage(policy.SanitizeBytes(buf.Bytes()))) //nolint:gosec // sanitized
}

var (
	headingTag = regexp.MustCompile(`<(/?)h([1-6])([\s>])`)
	imgTag     = regexp.MustCompile(`<img(\s)`)
)

// fitPage fits sanitized Markdown into a page: headings move down a level,
// since the page's own h1 is the repository's or the file's name, and
// images load only when scrolled to. It runs after the sanitizer, whose
// output has lowercase tags and no loading attributes of its own.
func fitPage(b []byte) []byte {
	b = headingTag.ReplaceAllFunc(b, func(m []byte) []byte {
		lvl := m[len(m)-2] // the digit, just before the space or >
		if lvl < '6' {
			lvl++
		}
		out := append([]byte{}, m...)
		out[len(out)-2] = lvl
		return out
	})
	return imgTag.ReplaceAll(b, []byte(`<img loading="lazy"$1`))
}

// linkRewriter points relative Markdown links and images into the repository.
type linkRewriter func(dest string, image bool) string

func (f linkRewriter) Transform(doc *ast.Document, _ text.Reader, _ parser.Context) {
	ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) { //nolint:errcheck
		if !entering {
			return ast.WalkContinue, nil
		}
		switch v := n.(type) {
		case *ast.Link:
			v.Destination = []byte(f(string(v.Destination), false))
		case *ast.Image:
			v.Destination = []byte(f(string(v.Destination), true))
		}
		return ast.WalkContinue, nil
	})
}

// codeFormatter writes the stylesheet for the classes highlightLines uses.
var codeFormatter = chromahtml.New(chromahtml.WithClasses(true))

// highlightLines colours a file's text and returns it a line at a time, for
// pages that interleave code with other columns (blame). The classes are
// the ones highlightCSS styles; wrap the lines in an element of class chroma.
func highlightLines(name, src string) []template.HTML {
	text := strings.Split(strings.TrimSuffix(src, "\n"), "\n")
	out := make([]template.HTML, len(text))
	if len(src) <= maxHighlightBytes {
		lexer := lexers.Match(name)
		if lexer == nil {
			lexer = lexers.Analyse(src)
		}
		if lexer != nil {
			if it, err := chroma.Coalesce(lexer).Tokenise(nil, src); err == nil {
				lines := chroma.SplitTokensIntoLines(it.Tokens())
				if len(lines) >= len(text) {
					for i := range out {
						var b strings.Builder
						for _, tok := range lines[i] {
							v := strings.TrimSuffix(tok.Value, "\n")
							if v == "" {
								continue
							}
							if cls := tokenClass(tok.Type); cls != "" {
								b.WriteString(`<span class="` + cls + `">` + template.HTMLEscapeString(v) + `</span>`)
							} else {
								b.WriteString(template.HTMLEscapeString(v))
							}
						}
						out[i] = template.HTML(b.String()) //nolint:gosec // tokens escaped
					}
					return out
				}
			}
		}
	}
	for i, l := range text {
		out[i] = template.HTML(template.HTMLEscapeString(l)) //nolint:gosec // escaped
	}
	return out
}

// tokenClass is the CSS class chroma's HTML formatter gives a token type.
func tokenClass(t chroma.TokenType) string {
	for ; t != 0; t = t.Parent() {
		if cls, ok := chroma.StandardTypes[t]; ok {
			return cls
		}
	}
	return chroma.StandardTypes[t]
}

var (
	codeCSSOnce sync.Once
	codeCSS     []byte
)

// highlightCSS is the colouring for highlighted code, light and dark.
func highlightCSS() []byte {
	codeCSSOnce.Do(func() {
		// Each scheme gets only its own rules: a dark style layered over a
		// light one keeps the light colours for tokens it doesn't name. The
		// scheme is the device's, unless Outpost's theme fixes one (see
		// themeMode), when the code has to match the page it sits on. The
		// scopes are in :where() so the rules weigh what they always have.
		light, dark := chromaCSS("github"), chromaCSS("github-dark")
		var buf bytes.Buffer
		buf.WriteString("@media not all and (prefers-color-scheme: dark) {\n")
		buf.WriteString(scopeCSS(light, `:where(:root:not([data-outpost="dark"]))`))
		buf.WriteString("}\n@media (prefers-color-scheme: dark) {\n")
		buf.WriteString(scopeCSS(dark, `:where(:root:not([data-outpost="light"]))`))
		buf.WriteString("}\n")
		buf.WriteString(scopeCSS(light, `:where(:root[data-outpost="light"])`))
		buf.WriteString(scopeCSS(dark, `:where(:root[data-outpost="dark"])`))
		// Under a theme the code's colours are the theme's, not GitHub's.
		// These rules weigh the same as the ones above and come after them,
		// and each sets everything those do, so they win outright.
		buf.WriteString(themedCodeCSS(`:where(:root[data-outpost])`))
		codeCSS = buf.Bytes()
	})
	return codeCSS
}

// codeRole is how a kind of token looks under Outpost's theme. Its colours
// are style.css's names for the theme's roles, so they follow the theme
// (outpost-service-spec.md §18, "Roles, not colours").
type codeRole struct {
	color, background, weight, style, decoration string
}

// themedCode colours code by the theme's roles: keywords and tags are its
// ink in bold (the accent is for links and what's selected, not data),
// strings its warning, numbers and constants its ok (as style.css's --ok
// pulls it toward the ink to read as text), comments its dim text, and a
// lexer's error its danger ink. A token type not named here takes the
// role of its nearest parent that is, and otherwise the code's own ink.
var themedCode = map[chroma.TokenType]codeRole{
	chroma.Keyword:           {color: "var(--text)", weight: "bold"},
	chroma.KeywordConstant:   {color: "var(--ok)"},
	chroma.NameTag:           {color: "var(--text)", weight: "bold"},
	chroma.NameConstant:      {color: "var(--ok)"},
	chroma.NameFunction:      {weight: "bold"},
	chroma.LiteralString:     {color: "var(--warn)"},
	chroma.LiteralNumber:     {color: "var(--ok)"},
	chroma.Comment:           {color: "var(--muted)", style: "italic"},
	chroma.Error:             {color: "var(--danger)"},
	chroma.GenericDeleted:    {color: "var(--del)", background: "var(--del-bg)"},
	chroma.GenericInserted:   {color: "var(--add)", background: "var(--add-bg)"},
	chroma.GenericError:      {color: "var(--danger)"},
	chroma.GenericTraceback:  {color: "var(--danger)"},
	chroma.GenericHeading:    {weight: "bold"},
	chroma.GenericSubheading: {color: "var(--muted)"},
	chroma.GenericOutput:     {color: "var(--muted)"},
	chroma.GenericPrompt:     {color: "var(--muted)"},
	chroma.GenericEmph:       {style: "italic"},
	chroma.GenericStrong:     {weight: "bold"},
	chroma.GenericUnderline:  {decoration: "underline"},
}

// themedCodeCSS is a rule under scope for the code as a whole and for
// every class a token can carry, in chromaCSS's form.
func themedCodeCSS(scope string) string {
	types := make([]chroma.TokenType, 0, len(chroma.StandardTypes))
	for t, cls := range chroma.StandardTypes {
		// The other negative types are the formatter's own structure,
		// which highlightLines doesn't write; plain text has no class.
		if cls != "" && (t >= 0 || t == chroma.Error) {
			types = append(types, t)
		}
	}
	slices.Sort(types)
	var b strings.Builder
	b.WriteString("/* PreWrapper */ " + scope + " .chroma { color: var(--text); background-color: transparent; }\n")
	for _, t := range types {
		r := codeRole{color: "inherit", background: "transparent", weight: "inherit", style: "inherit"}
		for p := t; ; p = p.Parent() {
			if role, ok := themedCode[p]; ok {
				r = mergeRole(r, role)
				break
			}
			if p == p.Parent() || p < 0 {
				break
			}
		}
		fmt.Fprintf(&b, "/* %s */ %s .chroma .%s { color: %s; background-color: %s; font-weight: %s; font-style: %s",
			t, scope, chroma.StandardTypes[t], r.color, r.background, r.weight, r.style)
		if r.decoration != "" {
			b.WriteString("; text-decoration: " + r.decoration)
		}
		b.WriteString(" }\n")
	}
	return b.String()
}

// mergeRole is base with whatever role sets.
func mergeRole(base, role codeRole) codeRole {
	set := func(dst *string, v string) {
		if v != "" {
			*dst = v
		}
	}
	set(&base.color, role.color)
	set(&base.background, role.background)
	set(&base.weight, role.weight)
	set(&base.style, role.style)
	set(&base.decoration, role.decoration)
	return base
}

// chromaCSS is a Chroma style's rules, one to a line, each led by a comment
// naming its token: "/* Keyword */ .chroma .k { ... }".
func chromaCSS(style string) string {
	var buf bytes.Buffer
	codeFormatter.WriteCSS(&buf, styles.Get(style)) //nolint:errcheck
	return buf.String()
}

// scopeCSS puts scope ahead of the selector of each rule in css, as
// chromaCSS writes them.
func scopeCSS(css, scope string) string {
	var b strings.Builder
	for _, line := range strings.SplitAfter(css, "\n") {
		if c, rule, ok := strings.Cut(line, "*/ "); ok && strings.HasPrefix(c, "/*") {
			line = c + "*/ " + scope + " " + rule
		}
		b.WriteString(line)
	}
	return b.String()
}
