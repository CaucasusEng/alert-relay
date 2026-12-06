package telegram

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/render"
)

// TestEscapeMatchesRenderFormatter pins the Provider.Escape contract: it must
// equal the render formatter of the default dialect.
func TestEscapeMatchesRenderFormatter(t *testing.T) {
	t.Parallel()
	p, err := New(Options{})
	assert.NoError(t, err)
	f := render.FormatterFor(domain.DialectTelegramHTML, nil)
	for _, in := range []string{"", "plain", "a & b < c > d \"q\"", "&lt;", "emoji 🔥", "it's"} {
		assert.Equal(t, f.Escape(in), p.Escape(in), "input %q", in)
	}
}

// TestStripMatchesRenderFormatter documents that the local fallback stripper
// agrees with render's Formatter.Strip on simple HTML. Links are excluded: the
// exact "text (url)" rendering is owned by render.
func TestStripMatchesRenderFormatter(t *testing.T) {
	t.Parallel()
	f := render.FormatterFor(domain.DialectTelegramHTML, nil)
	for _, in := range []string{"<b>x</b>", "5 &lt; 6 &amp; <i>y</i>", "<code>a</code> b", "no markup"} {
		assert.Equal(t, f.Strip(in), stripMarkup(in, ParseModeHTML), "input %q", in)
	}
}

func TestDefaultTemplateFor(t *testing.T) {
	t.Parallel()
	p, err := New(Options{})
	assert.NoError(t, err)
	for _, src := range []domain.SourceKind{domain.SourceAlertmanager, domain.SourceGrafana, "zabbix"} {
		html := p.DefaultTemplateFor(src, domain.DialectTelegramHTML)
		md := p.DefaultTemplateFor(src, domain.DialectTelegramMDV2)
		assert.NotEmpty(t, html, "html %q", src)
		assert.NotEmpty(t, md, "markdownv2 %q", src)
		assert.NotEqual(t, html, md, "the MarkdownV2 default differs from the HTML one for %q", src)
		assert.Equal(t, html, p.DefaultTemplate(src), "DefaultTemplate stays the HTML default")
		assert.Equal(t, html, p.DefaultTemplateFor(src, domain.DialectPlain), "plain keeps the Get behaviour")
	}
}
