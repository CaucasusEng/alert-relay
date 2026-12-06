// Package defaults embeds the built-in default templates per provider and
// source.
package defaults

import (
	"embed"
	"strings"
)

//go:embed telegram/*.tmpl telegram/markdownv2/*.tmpl whatsapp/*.tmpl plain.tmpl
var files embed.FS

// Get returns the default template text for a provider and a source
// ("alertmanager", "grafana", ...). It tries <provider>/<source>.tmpl, then
// <provider>/generic.tmpl, then plain.tmpl, so it never returns an empty
// string. Line endings are normalised to LF and the trailing newline is
// removed, so the rendered text does not end with a blank line.
func Get(provider, source string) string {
	return lookup([]string{path(provider, source), path(provider, "generic")})
}

// GetDialect is Get for a message dialect (domain.Dialect value). Telegram
// MarkdownV2 needs literal punctuation such as parentheses escaped, so
// "telegram_markdownv2" selects <provider>/markdownv2/<source>.tmpl first; every
// other dialect gets the Get result.
func GetDialect(provider, source, dialect string) string {
	if dialect == "telegram_markdownv2" && word(provider) && word(source) {
		base := provider + "/markdownv2/"
		if s := lookupFirst([]string{base + source, base + "generic"}); s != "" {
			return s
		}
	}
	return Get(provider, source)
}

func lookup(names []string) string {
	if s := lookupFirst(names); s != "" {
		return s
	}
	return lookupFirst([]string{"plain"})
}

func lookupFirst(names []string) string {
	for _, name := range names {
		if name == "" {
			continue
		}
		if b, err := files.ReadFile(name + ".tmpl"); err == nil {
			s := strings.ReplaceAll(string(b), "\r\n", "\n")
			return strings.TrimRight(s, "\n")
		}
	}
	return ""
}

// path builds the embedded file stem for a provider and source. Names must be
// simple lower-case words; anything else yields "" (no file).
func path(provider, source string) string {
	if !word(provider) || !word(source) {
		return ""
	}
	return provider + "/" + source
}

func word(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		ok := r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-'
		if !ok {
			return false
		}
	}
	return true
}
