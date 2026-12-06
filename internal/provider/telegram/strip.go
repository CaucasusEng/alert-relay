package telegram

import (
	"html"
	"strings"
)

// stripMarkup converts text rendered for a Telegram parse_mode to the plain text a
// reader sees, for the one-shot "can't parse entities" fallback. Links keep
// their URL as "text (url)" so no information is lost.
//
// This deliberately differs from render.Formatter.Strip in two ways: links keep
// their URL (render drops it) and MarkdownV2 blockquote/spoiler markers are
// removed. On markup without links the two agree (see render_parity_test.go).
// Calling render.FormatterFor(d).Strip instead is a one-line change if a
// single implementation is preferred.
func stripMarkup(text, parseMode string) string {
	switch parseMode {
	case ParseModeHTML:
		return stripHTML(text)
	case ParseModeMarkdownV2:
		return stripMarkdownV2(text)
	default:
		return text
	}
}

func stripHTML(s string) string {
	var out strings.Builder
	var href string
	var linkStart int
	for i := 0; i < len(s); {
		if s[i] != '<' {
			j := strings.IndexByte(s[i:], '<')
			if j < 0 {
				j = len(s) - i
			}
			out.WriteString(html.UnescapeString(s[i : i+j]))
			i += j
			continue
		}
		end := strings.IndexByte(s[i:], '>')
		if end < 0 { // a lone "<": keep it as text
			out.WriteString(html.UnescapeString(s[i:]))
			break
		}
		tag := s[i+1 : i+end]
		i += end + 1
		name, attrs, _ := strings.Cut(strings.TrimSpace(tag), " ")
		switch strings.ToLower(name) {
		case "a":
			href = attrValue(attrs, "href")
			linkStart = out.Len()
		case "/a":
			if href != "" {
				text := out.String()[linkStart:]
				if text != href {
					out.WriteString(" (" + href + ")")
				}
			}
			href = ""
		}
	}
	return out.String()
}

// attrValue extracts a double- or single-quoted attribute value.
func attrValue(attrs, key string) string {
	idx := strings.Index(attrs, key+"=")
	if idx < 0 {
		return ""
	}
	rest := attrs[idx+len(key)+1:]
	if rest == "" || (rest[0] != '"' && rest[0] != '\'') {
		return ""
	}
	q := rest[0]
	end := strings.IndexByte(rest[1:], q)
	if end < 0 {
		return ""
	}
	return html.UnescapeString(rest[1 : 1+end])
}

// stripMarkdownV2 removes backslash escapes and unescaped formatting markers.
// "[text](url)" becomes "text (url)".
func stripMarkdownV2(s string) string {
	var out strings.Builder
	atLineStart := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			if i+1 < len(s) {
				i++
				out.WriteByte(s[i])
				atLineStart = s[i] == '\n'
			}
			continue
		case '*', '_', '~', '`':
			continue
		case '|':
			if i+1 < len(s) && s[i+1] == '|' {
				i++
				continue
			}
		case '>':
			if atLineStart {
				continue
			}
		case '[':
			if text, url, n, ok := parseMDLink(s[i:]); ok {
				out.WriteString(stripMarkdownV2(text))
				if url != "" && url != text {
					out.WriteString(" (" + url + ")")
				}
				i += n - 1
				atLineStart = false
				continue
			}
		}
		out.WriteByte(c)
		atLineStart = c == '\n'
	}
	return out.String()
}

// parseMDLink parses "[text](url)" at the start of s and returns its parts and
// the number of bytes consumed. Inside the URL only "\)" and "\\" are escapes.
func parseMDLink(s string) (text, url string, n int, ok bool) {
	var t strings.Builder
	i := 1
	for ; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			t.WriteString(s[i : i+2])
			i++
			continue
		}
		if s[i] == ']' {
			break
		}
		t.WriteByte(s[i])
	}
	if i+1 >= len(s) || s[i] != ']' || s[i+1] != '(' {
		return "", "", 0, false
	}
	var u strings.Builder
	for j := i + 2; j < len(s); j++ {
		switch s[j] {
		case '\\':
			if j+1 < len(s) {
				j++
				u.WriteByte(s[j])
			}
		case ')':
			return t.String(), u.String(), j + 1, true
		default:
			u.WriteByte(s[j])
		}
	}
	return "", "", 0, false
}
