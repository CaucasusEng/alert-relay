package webfmt_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/NoobforAl/alert-relay/internal/httpapi/web/webfmt"
)

func TestNormalize(t *testing.T) {
	t.Parallel()
	in := "<div>  \r\n\t<p>x</p>\t\n\n\n<pre>\n  keep   \n</pre>\n{{ if .A }}\n  a   \n{{ end }}\n\n\n"
	want := "<div>\n  <p>x</p>\n\n\n<pre>\n  keep   \n</pre>\n{{ if .A }}\n  a\n{{ end }}\n"
	assert.Equal(t, want, webfmt.Normalize(in))
	assert.Equal(t, want, webfmt.Normalize(webfmt.Normalize(in)), "idempotent")
}
