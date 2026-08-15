// Package htmlextract pulls clean prose out of Wikipedia-style HTML
// fragments stored in anime.wikipedia_production_html.
//
// The output is markdown-ish, not pretty HTML: section headings
// become "## Title" lines, paragraphs are joined with blank lines,
// list items are bulleted. The model sees structure without parsing
// HTML in its own head.
//
// Skipped on purpose:
//   - <script>, <style>, <noscript>
//   - Navboxes, infoboxes, references blocks (.navbox, .infobox, .reflist, .references, ol.references)
//   - In-text citation sups (<sup class="reference">)
//   - Edit links (.mw-editsection)
//   - Sections whose heading matches Plot / Synopsis / Story / Cast /
//     Episodes / References / External links — the synopsis column
//     already covers the first batch and the rest is noise.
//
// The result is bounded by Wikipedia's own structure (most articles
// produce 2–15 KB of clean prose); no hard byte cap is applied so a
// genuinely long Production section survives intact.
package htmlextract

import (
	"strings"

	"golang.org/x/net/html"
)

// Result is what Wikipedia returns. NSections is the number of
// retained <h2>/<h3>/<h4> headings — useful both as a quality signal
// and as a "did we get anything?" check by callers.
type Result struct {
	Text      string
	NSections int
}

// Wikipedia parses HTML and returns the cleaned prose. If parsing
// fails it returns an empty Result rather than an error; the caller
// can treat it as "no production notes available" without special
// casing parser failures.
func Wikipedia(htmlSrc string) Result {
	if strings.TrimSpace(htmlSrc) == "" {
		return Result{}
	}
	doc, err := html.Parse(strings.NewReader(htmlSrc))
	if err != nil {
		return Result{}
	}
	w := &walker{}
	w.visit(doc)
	return Result{
		Text:      finalizeText(w.out.String()),
		NSections: w.sections,
	}
}

// elideHeadings is the case-insensitive prefix set for sections we
// drop. Matched against the section's heading text. The model already
// has the synopsis via anime.description, so re-shipping plot/cast/
// episodes / references is pure waste.
var elideHeadings = []string{
	"plot", "synopsis", "story", "cast", "characters",
	"episode list", "episodes", "release", "home media",
	"references", "external links", "notes", "footnotes",
	"see also", "bibliography",
}

// skipClasses are CSS class substrings that mark elements we never
// want to descend into. Wikipedia uses these consistently.
var skipClasses = []string{
	"navbox", "infobox", "reflist", "references",
	"mw-editsection", "noprint", "metadata", "ambox",
	"hatnote", "sistersitebox", "shortdescription",
}

type walker struct {
	out         strings.Builder
	sections    int
	skipDepth   int    // >0 means we're inside an elided section
	skipHeading string // for debug
}

func (w *walker) visit(n *html.Node) {
	if n == nil {
		return
	}

	// Subtree filters: skip whole subtrees by tag.
	if n.Type == html.ElementNode {
		switch n.Data {
		case "script", "style", "noscript", "table":
			return
		case "sup":
			// Skip citation superscripts; keep other sups.
			if hasClassContaining(n, "reference") {
				return
			}
		}
		if hasAnySkipClass(n) {
			return
		}
	}

	// Headings: H2/H3/H4. H2 typically marks top-level sections;
	// flush the previous paragraph state before transitioning.
	if n.Type == html.ElementNode && (n.Data == "h2" || n.Data == "h3" || n.Data == "h4") {
		title := strings.TrimSpace(textOf(n))
		if title == "" {
			return
		}
		// Decide if the section that THIS heading introduces should
		// be skipped. We toggle skipDepth on the heading boundary;
		// since headings have no children at the section level
		// (siblings own the body), we set a flag that the caller's
		// walk respects.
		if shouldElide(title) {
			w.skipDepth = headingLevel(n.Data) // remember level we elide
			w.skipHeading = title
			return
		}
		// Coming back from an elided section if a higher-level
		// heading appears.
		if w.skipDepth > 0 && headingLevel(n.Data) <= w.skipDepth {
			w.skipDepth = 0
			w.skipHeading = ""
		}
		w.out.WriteString("\n## ")
		w.out.WriteString(title)
		w.out.WriteString("\n\n")
		w.sections++
		return
	}

	// If we're inside an elided section, drop everything until a new
	// heading of the same or higher level. We can't see "same level"
	// here easily because the DOM is flat at the section level; in
	// practice the next H2 resets skipDepth via the branch above.
	if w.skipDepth > 0 {
		return
	}

	// Paragraph-like nodes emit their text content as a single block.
	// <p>, <li>, <dd>.
	if n.Type == html.ElementNode && (n.Data == "p" || n.Data == "li" || n.Data == "dd") {
		text := strings.TrimSpace(textOf(n))
		if text == "" {
			return
		}
		switch n.Data {
		case "li":
			w.out.WriteString("- ")
		case "dd":
			w.out.WriteString("  ")
		}
		w.out.WriteString(text)
		w.out.WriteString("\n\n")
		return
	}

	// Otherwise: descend.
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		w.visit(c)
	}
}

// textOf returns concatenated text-node content under n, skipping
// known noise subtrees on the way down. Used for headings and for
// "leaf" content of <p>/<li>/<dd>.
func textOf(n *html.Node) string {
	var sb strings.Builder
	var rec func(*html.Node)
	rec = func(x *html.Node) {
		if x == nil {
			return
		}
		if x.Type == html.ElementNode {
			switch x.Data {
			case "script", "style", "noscript", "table":
				return
			case "sup":
				if hasClassContaining(x, "reference") {
					return
				}
			case "span":
				if hasClassContaining(x, "mw-editsection") {
					return
				}
			}
			if hasAnySkipClass(x) {
				return
			}
		}
		if x.Type == html.TextNode {
			sb.WriteString(x.Data)
		}
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			rec(c)
		}
	}
	rec(n)
	// Collapse whitespace within the chunk so multi-line HTML text
	// reads as a single paragraph.
	return collapseWS(sb.String())
}

// finalizeText collapses runs of blank lines and trims edges.
func finalizeText(s string) string {
	// Collapse any run of 3+ newlines down to exactly 2.
	for strings.Contains(s, "\n\n\n") {
		s = strings.ReplaceAll(s, "\n\n\n", "\n\n")
	}
	return strings.TrimSpace(s)
}

func collapseWS(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func headingLevel(tag string) int {
	switch tag {
	case "h2":
		return 2
	case "h3":
		return 3
	case "h4":
		return 4
	}
	return 0
}

// shouldElide returns true if a section with this heading title
// should be dropped.
func shouldElide(title string) bool {
	low := strings.ToLower(strings.TrimSpace(title))
	for _, prefix := range elideHeadings {
		if low == prefix || strings.HasPrefix(low, prefix+" ") {
			return true
		}
	}
	return false
}

// hasAnySkipClass returns true if the element has a `class` attribute
// containing any token in skipClasses.
func hasAnySkipClass(n *html.Node) bool {
	if n.Type != html.ElementNode {
		return false
	}
	for _, attr := range n.Attr {
		if attr.Key != "class" {
			continue
		}
		low := strings.ToLower(attr.Val)
		for _, skip := range skipClasses {
			if strings.Contains(low, skip) {
				return true
			}
		}
	}
	return false
}

// hasClassContaining returns true if the element has class containing
// the given substring (case-insensitive). Convenience for the more
// specific filters above.
func hasClassContaining(n *html.Node, needle string) bool {
	if n.Type != html.ElementNode {
		return false
	}
	for _, attr := range n.Attr {
		if attr.Key == "class" && strings.Contains(strings.ToLower(attr.Val), needle) {
			return true
		}
	}
	return false
}
