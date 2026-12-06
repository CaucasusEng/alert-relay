package telegram

import (
	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/render/defaults"
)

// DefaultTemplate returns the built-in Telegram template for a source in the
// default (HTML) dialect. The text lives in internal/render/defaults; unknown
// sources get telegram/generic.
func (*Provider) DefaultTemplate(source domain.SourceKind) string {
	return defaults.Get(Name, string(source))
}

// DefaultTemplateFor returns the built-in template for a source in the given
// dialect: the MarkdownV2 variants (literal punctuation pre-escaped) for
// domain.DialectTelegramMDV2, the HTML ones otherwise. Provider.DefaultTemplate
// has no access to the destination config, so callers that resolve a dialect
// (DialectResolver.Dialect(cfg)) should prefer this method.
func (*Provider) DefaultTemplateFor(source domain.SourceKind, dialect domain.Dialect) string {
	return defaults.GetDialect(Name, string(source), string(dialect))
}
