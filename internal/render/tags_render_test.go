package render

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

func taggedGroup(tags map[string]string) domain.AlertGroup {
	return domain.AlertGroup{
		Source:   domain.SourceAlertmanager,
		Format:   "alertmanager-v4",
		Status:   domain.StatusFiring,
		GroupKey: "k",
		Tags:     tags,
		Alerts: []domain.Alert{{
			Status:      domain.StatusFiring,
			Labels:      map[string]string{"alertname": "A", "env": "label-env"},
			Annotations: map[string]string{},
		}},
	}
}

func TestData_TagsField(t *testing.T) {
	t.Parallel()
	f, ok := reflect.TypeFor[Data]().FieldByName("Tags")
	require.True(t, ok, "render.Data has a Tags field")
	assert.Equal(t, reflect.TypeFor[map[string]string](), f.Type)
}

func TestRender_TagsInTemplates(t *testing.T) {
	t.Parallel()
	e := testEngine()
	g := taggedGroup(map[string]string{"env": "prod", "team": "db"})

	tests := []struct {
		name, tmpl, want string
	}{
		{"field access", `{{ .Tags.env }}`, "prod"},
		{"two tags", `{{ .Tags.env }}/{{ .Tags.team }}`, "prod/db"},
		{"missing tag renders empty like a missing label", `[{{ .Tags.nope }}]`, "[]"},
		{"missing label renders empty (reference behaviour)", `[{{ .CommonLabels.nope }}]`, "[]"},
		{"index", `{{ index .Tags "env" }}`, "prod"},
		{"index missing", `[{{ index .Tags "nope" }}]`, "[]"},
		{"if on tag", `{{ if .Tags.env }}has env{{ end }}`, "has env"},
		{"if on missing tag", `{{ if .Tags.nope }}x{{ else }}none{{ end }}`, "none"},
		{"eq", `{{ if eq .Tags.env "prod" }}P{{ end }}`, "P"},
		{"len", `{{ len .Tags }}`, "2"},
		{"range is sorted by name", `{{ range $k, $v := .Tags }}{{ $k }}={{ $v }};{{ end }}`, "env=prod;team=db;"},
		{"tag is separate from the label of the same name", `{{ .Tags.env }}|{{ (index .Alerts 0).Labels.env }}`, "prod|label-env"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := renderText(t, e, domain.DialectPlain, g, tc.tmpl)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestRender_NoTagsIsAnEmptyMap(t *testing.T) {
	t.Parallel()
	e := testEngine()
	for _, g := range []domain.AlertGroup{taggedGroup(nil), taggedGroup(map[string]string{})} {
		got, err := renderText(t, e, domain.DialectPlain, g, `[{{ .Tags.env }}][{{ len .Tags }}]`)
		require.NoError(t, err)
		assert.Equal(t, "[][0]", got)
	}
}

func TestRender_TemplateCannotMutateTags(t *testing.T) {
	t.Parallel()
	e := testEngine()
	g := taggedGroup(map[string]string{"env": "prod"})
	_, err := renderText(t, e, domain.DialectPlain, g, `{{ .Tags.env }}`)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"env": "prod"}, g.Tags)
	assert.Equal(t, "prod", prepare(testReq(g, "x"), fixedNow, fixedNow.Location()).base.Tags["env"])
}

// TestRender_TagsAreEscapedLikeLabels is the injection guard: tags come from the
// URL and from headers, so the dialect must neutralise every formatting
// character exactly as it does for a label value.
func TestRender_TagsAreEscapedLikeLabels(t *testing.T) {
	t.Parallel()
	e := testEngine()
	const evil = `<b>x</b> & <a href="http://evil">y</a> *bold* _it_ ~s~ ` + "`c`" + ` [l](u) #h .!-`

	tests := []struct {
		name    string
		dialect domain.Dialect
		must    []string
		mustNot []string
	}{
		{
			name: "telegram html", dialect: domain.DialectTelegramHTML,
			must:    []string{`&lt;b&gt;x&lt;/b&gt; &amp; &lt;a href=&quot;http://evil&quot;&gt;y&lt;/a&gt;`},
			mustNot: []string{"<b>", "</b>", "<a ", "</a>"},
		},
		{
			name: "telegram markdownv2", dialect: domain.DialectTelegramMDV2,
			must:    []string{`\*bold\*`, `\_it\_`, `\~s\~`, `\` + "`" + `c\` + "`", `\[l\]\(u\)`, `\#h`, `\.\!\-`},
			mustNot: []string{" *bold* ", " _it_ ", " ~s~ "},
		},
		{
			name: "whatsapp", dialect: domain.DialectWhatsApp,
			must:    []string{"\u200b*\u200bbold\u200b*\u200b", "\u200b_\u200bit\u200b_\u200b", "\u200b~\u200bs\u200b~\u200b", "\u200b`\u200bc\u200b`\u200b"},
			mustNot: []string{" *bold* ", " _it_ ", " ~s~ ", " `c` "},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tagged, err := renderText(t, e, tc.dialect, taggedGroup(map[string]string{"env": evil}), `X {{ .Tags.env }} Y`)
			require.NoError(t, err)
			labeled := taggedGroup(nil)
			labeled.Alerts[0].Labels["env"] = evil
			viaLabel, err := renderText(t, e, tc.dialect, labeled, `X {{ (index .Alerts 0).Labels.env }} Y`)
			require.NoError(t, err)

			assert.Equal(t, viaLabel, tagged, "a tag value is escaped exactly like a label value")
			for _, s := range tc.must {
				assert.Contains(t, tagged, s)
			}
			for _, s := range tc.mustNot {
				assert.NotContains(t, tagged, s)
			}
		})
	}
}
