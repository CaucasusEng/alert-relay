package source

import (
	"fmt"
	"strings"
)

// SecretPlaceholder is the literal text a Guide uses wherever the ingest
// secret belongs. The server never embeds a real secret in a guide; the UI
// substitutes the one-time secret client-side.
const SecretPlaceholder = "<SECRET>"

// YAMLQuote returns s as a YAML single-quoted scalar (a quote is doubled), so
// URLs, user names and header names can be embedded in snippets safely.
func YAMLQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// FormatGuide renders g as plain text: the title, numbered steps and each
// snippet in a fenced block. It is the stable form used by guide golden tests.
func FormatGuide(g Guide) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n", g.Title)
	for i, s := range g.Steps {
		fmt.Fprintf(&b, "%d. %s\n", i+1, s)
	}
	for _, sn := range g.Snippets {
		fmt.Fprintf(&b, "\n## %s (%s)\n```%s\n%s", sn.Title, sn.Language, sn.Language, sn.Content)
		if !strings.HasSuffix(sn.Content, "\n") {
			b.WriteByte('\n')
		}
		b.WriteString("```\n")
	}
	return b.String()
}
