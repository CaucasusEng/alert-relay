package defaults

import (
	"embed"
	"strings"
)

//go:embed starters/minimal.tmpl starters/telegram/*.tmpl starters/whatsapp/*.tmpl
var starterFiles embed.FS

// Starter is a ready-made message template a user can start from.
type Starter struct {
	ID          string // "minimal" | "standard" | "detailed"
	Name        string
	Description string
	Template    string
}

// Starters returns the three starter templates for a provider and a source:
// Minimal (title and counts), Standard (the built-in default) and Detailed
// (all labels, annotations and links). A source without its own files uses the
// provider's generic ones. It returns nil for a provider without starters.
// The templates are written for the provider's default message style.
func Starters(provider, source string) []Starter {
	if !word(provider) || (provider != "telegram" && provider != "whatsapp") {
		return nil
	}
	minimal := readStarter("starters/minimal")
	detailed := readStarter("starters/" + provider + "/" + sourceStem(provider, source) + ".detailed")
	if minimal == "" || detailed == "" {
		return nil
	}
	return []Starter{
		{ID: "minimal", Name: "Minimal", Description: "Just the title and how many alerts are firing or resolved.", Template: minimal},
		{ID: "standard", Name: "Standard", Description: "The built-in message: each alert with its summary, start time and a link.", Template: Get(provider, source)},
		{ID: "detailed", Name: "Detailed", Description: "Everything: all labels, all notes, tags and links.", Template: detailed},
	}
}

// sourceStem picks the starter file stem: the source itself when it has
// files, else "generic".
func sourceStem(provider, source string) string {
	if word(source) {
		if _, err := starterFiles.ReadFile("starters/" + provider + "/" + source + ".detailed.tmpl"); err == nil {
			return source
		}
	}
	return "generic"
}

func readStarter(name string) string {
	b, err := starterFiles.ReadFile(name + ".tmpl")
	if err != nil {
		return ""
	}
	return strings.TrimRight(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
}
