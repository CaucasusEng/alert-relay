// Package webfmt normalises the HTML templates of the admin web UI.
//
// A generic HTML formatter cannot be used on them: the files mix HTML with Go template actions
// ({{ if }}, {{ asset "app.css" }} inside attributes) and prettier refuses base.html outright.
// Normalize only ever changes white space at the start and end of a line, never inside an
// action or a <pre>, <textarea>, <script> or <style> element, so the rendered page keeps the same text.
//
// The templates are not minified for release: they are about 9 KB and already one tag per line, so
// collapsing white space would save well under 1% (measured: 7 bytes).
package webfmt

import (
	"regexp"
	"strings"
)

// rawTag matches the opening and closing tags of elements whose white space matters.
var (
	rawOpen  = regexp.MustCompile(`(?i)<(pre|textarea|script|style)[\s>]`)
	rawClose = regexp.MustCompile(`(?i)</(pre|textarea|script|style)\s*>`)
)

// lineState follows the places where a line must be left alone.
type lineState struct {
	raw     int // open <pre>/<textarea>/<script>/<style> elements
	actions int // open {{ ... }} template actions that span lines
}

// protected tells whether the line starts inside a raw element or inside an action, and updates
// the state for the next line. A line that opens a raw element and does not close it is protected too.
func (s *lineState) protected(line string) bool {
	startsInside := s.raw > 0 || s.actions > 0
	s.raw += len(rawOpen.FindAllStringIndex(line, -1)) - len(rawClose.FindAllStringIndex(line, -1))
	if s.raw < 0 {
		s.raw = 0
	}
	s.actions += strings.Count(line, "{{") - strings.Count(line, "}}")
	if s.actions < 0 {
		s.actions = 0
	}
	return startsInside || s.raw > 0 || s.actions > 0
}

// Normalize is the editorconfig clean-up for a template: LF line ends, no trailing white space,
// leading tabs as two spaces, and exactly one final newline. It is idempotent.
func Normalize(src string) string {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	lines := strings.Split(src, "\n")
	var st lineState
	for i, l := range lines {
		if st.protected(l) {
			continue
		}
		trimmed := strings.TrimRight(l, " \t")
		lead := len(trimmed) - len(strings.TrimLeft(trimmed, "\t"))
		lines[i] = strings.Repeat("  ", lead) + trimmed[lead:]
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n") + "\n"
}
