package sourcetest

import (
	"errors"
	"net/http"
	"path"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/source"
)

// RunSourceContract runs the table tests every source.Source must pass
// name and fixtures present, every sample fixture parses with the
// output invariants and is detected by its own source, malformed bodies fail
// with source.ErrInvalidPayload, hostile bodies never panic, Detect is
// deterministic, and Parse tolerates nil headers. Parser packages call it from
// their own tests next to the fixture-specific assertions.
func RunSourceContract(t *testing.T, src source.Source) {
	t.Helper()

	require.NotEmpty(t, src.Name())
	assert.NotEqual(t, domain.SourceAuto, src.Name())

	t.Run("SampleFixtures", func(t *testing.T) {
		fixtures := src.SampleFixtures()
		var haveFiring, haveResolved, haveGrouped bool
		for _, f := range fixtures {
			stem := path.Base(f.Name)
			haveFiring = haveFiring || strings.Contains(stem, "firing")
			haveResolved = haveResolved || strings.Contains(stem, "resolved")
			haveGrouped = haveGrouped || strings.Contains(stem, "grouped")

			t.Run(f.Name, func(t *testing.T) {
				assert.True(t, strings.HasPrefix(f.Name, string(src.Name())+"/"), "fixture name must be <source>/<stem>")
				assert.NotEmpty(t, f.Description)
				require.NotEmpty(t, f.Body)

				g, err := src.Parse(f.Body, f.Header)
				require.NoError(t, err)
				CheckInvariants(t, g, f.Body)
				assert.Equal(t, src.Name(), g.Source)

				score, ok := src.Detect(source.NewRequest(f.Header, f.Body))
				assert.True(t, ok, "own fixture must be detected (score %d)", score)
				score2, ok2 := src.Detect(source.NewRequest(f.Header, f.Body))
				assert.Equal(t, score, score2)
				assert.Equal(t, ok, ok2)
			})
		}
		assert.True(t, haveFiring, "a firing fixture is required")
		assert.True(t, haveResolved, "a resolved fixture is required")
		assert.True(t, haveGrouped, "a grouped fixture is required")
	})

	t.Run("InvalidBodies", func(t *testing.T) {
		for name, body := range map[string][]byte{
			"nil":        nil,
			"empty":      {},
			"blank":      []byte(" \n\t "),
			"null":       []byte("null"),
			"number":     []byte("42"),
			"string":     []byte(`"alerts"`),
			"array":      []byte(`[{"status":"firing"}]`),
			"truncated":  []byte(`{"alerts": [{"status":"firing"`),
			"not json":   []byte("<html>502</html>"),
			"trailing":   []byte(`{"alerts":[]} {"alerts":[]}`),
			"bad escape": []byte(`{"receiver":"a\qb"}`),
		} {
			t.Run(name, func(t *testing.T) {
				_, err := src.Parse(body, nil)
				require.Error(t, err)
				assert.True(t, errors.Is(err, source.ErrInvalidPayload), "got %v", err)
			})
		}
	})

	t.Run("HostileBodiesDoNotPanic", func(t *testing.T) {
		for name, body := range map[string][]byte{
			"empty object":      []byte(`{}`),
			"alerts object":     []byte(`{"alerts":{}}`),
			"alerts string":     []byte(`{"alerts":"x"}`),
			"alerts null":       []byte(`{"alerts":null}`),
			"alert elements":    []byte(`{"alerts":[null,1,"x",[],{}]}`),
			"all null fields":   []byte(`{"alerts":[{"status":null,"labels":null,"annotations":null,"startsAt":null,"endsAt":null}],"groupLabels":null,"status":null}`),
			"deep nesting":      []byte(strings.Repeat(`{"a":`, 500) + `1` + strings.Repeat(`}`, 500)),
			"numbers as text":   []byte(`{"alerts":[{"labels":{"a":1,"b":true,"c":null,"d":{"x":1},"e":[1]}}],"truncatedAlerts":"7","version":4}`),
			"duplicate keys":    []byte(`{"status":"firing","status":"resolved","alerts":[],"alerts":[{"status":"firing"}]}`),
			"invalid utf8":      []byte("{\"receiver\":\"a\xffb\",\"alerts\":[{\"labels\":{\"k\xfe\":\"v\xc3\"}}]}"),
			"bom prefix":        append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{"alerts":[]}`)...),
			"unicode escapes":   []byte(`{"receiver":"\ud800","alerts":[{"labels":{"\udfff":"\u0000"}}]}`),
			"huge number":       []byte(`{"truncatedAlerts":1e400,"alerts":[]}`),
			"negative number":   []byte(`{"truncatedAlerts":-5,"alerts":[]}`),
			"garbage timestamp": []byte(`{"alerts":[{"startsAt":"yesterday","endsAt":12345}]}`),
		} {
			t.Run(name, func(t *testing.T) {
				var (
					g   domain.AlertGroup
					err error
				)
				require.NotPanics(t, func() { g, err = src.Parse(body, http.Header{}) })
				if err == nil {
					CheckInvariants(t, g, body)
				} else {
					assert.True(t,
						errors.Is(err, source.ErrInvalidPayload) || errors.Is(err, source.ErrUnrecognized),
						"error must wrap a source sentinel: %v", err)
				}
				require.NotPanics(t, func() { src.Detect(source.NewRequest(nil, body)) })
			})
		}
	})
}
