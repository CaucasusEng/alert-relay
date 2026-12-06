package auth_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/auth"
	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/secrets"
)

const (
	secretA = "fake-primary-secret-0001"
	secretB = "fake-previous-secret-0002"
)

var now = time.Unix(1_700_000_000, 0)

func sec(vals ...string) []secrets.Secret {
	out := make([]secrets.Secret, 0, len(vals))
	for _, v := range vals {
		out = append(out, secrets.Secret(v))
	}
	return out
}

func hdr(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Add(kv[i], kv[i+1])
	}
	return h
}

func basic(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

func reasonOf(t *testing.T, err error) auth.Reason {
	t.Helper()
	var ae *auth.Error
	require.True(t, errors.As(err, &ae), "error must be *auth.Error, got %T", err)
	assert.Equal(t, "unauthorized", ae.Error(), "message must stay generic")
	return ae.Reason
}

func TestNeedsBody(t *testing.T) {
	t.Parallel()
	assert.True(t, auth.NeedsBody(domain.EndpointAuth{Mode: domain.AuthHMAC}))
	for _, m := range []domain.AuthMode{domain.AuthBasic, domain.AuthBearer, domain.AuthHeader, ""} {
		assert.False(t, auth.NeedsBody(domain.EndpointAuth{Mode: m}), string(m))
	}
}

func TestVerify_HeaderModes(t *testing.T) {
	t.Parallel()
	basicAuth := domain.EndpointAuth{Mode: domain.AuthBasic, Username: "grafana"}
	bearerAuth := domain.EndpointAuth{Mode: domain.AuthBearer}
	headerAuth := domain.EndpointAuth{Mode: domain.AuthHeader, HeaderName: "X-Relay-Key"}

	tests := []struct {
		name   string
		auth   domain.EndpointAuth
		header http.Header
		valid  []secrets.Secret
		want   auth.Reason // "" = success
	}{
		{"basic ok", basicAuth, hdr("Authorization", basic("grafana", secretA)), sec(secretA), ""},
		{"basic scheme case-insensitive", basicAuth, hdr("Authorization", "bAsIc "+base64.StdEncoding.EncodeToString([]byte("grafana:"+secretA))), sec(secretA), ""},
		{"basic password containing colon", basicAuth, hdr("Authorization", basic("grafana", "a:b")), sec("a:b"), ""},
		{"basic previous secret (rotation)", basicAuth, hdr("Authorization", basic("grafana", secretB)), sec(secretA, secretB), ""},
		{"basic wrong user", basicAuth, hdr("Authorization", basic("other", secretA)), sec(secretA), auth.ReasonInvalid},
		{"basic wrong password", basicAuth, hdr("Authorization", basic("grafana", "nope")), sec(secretA), auth.ReasonInvalid},
		{"basic missing header", basicAuth, hdr(), sec(secretA), auth.ReasonMissing},
		{"basic wrong scheme", basicAuth, hdr("Authorization", "Bearer "+secretA), sec(secretA), auth.ReasonMalformed},
		{"basic bad base64", basicAuth, hdr("Authorization", "Basic !!!not-base64!!!"), sec(secretA), auth.ReasonMalformed},
		{"basic no colon", basicAuth, hdr("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("grafana"))), sec(secretA), auth.ReasonMalformed},
		{"basic scheme only", basicAuth, hdr("Authorization", "Basic"), sec(secretA), auth.ReasonMalformed},
		{"basic empty configured username never matches", domain.EndpointAuth{Mode: domain.AuthBasic}, hdr("Authorization", basic("", secretA)), sec(secretA), auth.ReasonInvalid},
		{"basic duplicated header", basicAuth, hdr("Authorization", basic("grafana", secretA), "Authorization", basic("grafana", secretA)), sec(secretA), auth.ReasonMalformed},

		{"bearer ok", bearerAuth, hdr("Authorization", "Bearer "+secretA), sec(secretA), ""},
		{"bearer scheme lower-case", bearerAuth, hdr("Authorization", "bearer "+secretA), sec(secretA), ""},
		{"bearer previous secret", bearerAuth, hdr("Authorization", "Bearer "+secretB), sec(secretA, secretB), ""},
		{"bearer only previous valid after finish-rotation is gone", bearerAuth, hdr("Authorization", "Bearer "+secretB), sec(secretA), auth.ReasonInvalid},
		{"bearer wrong", bearerAuth, hdr("Authorization", "Bearer wrong"), sec(secretA), auth.ReasonInvalid},
		{"bearer prefix of secret", bearerAuth, hdr("Authorization", "Bearer "+secretA[:10]), sec(secretA), auth.ReasonInvalid},
		{"bearer secret plus suffix", bearerAuth, hdr("Authorization", "Bearer "+secretA+"x"), sec(secretA), auth.ReasonInvalid},
		{"bearer missing", bearerAuth, hdr(), sec(secretA), auth.ReasonMissing},
		{"bearer empty token", bearerAuth, hdr("Authorization", "Bearer "), sec(secretA), auth.ReasonMalformed},
		{"bearer wrong scheme", bearerAuth, hdr("Authorization", "Token "+secretA), sec(secretA), auth.ReasonMalformed},
		{"bearer no valid secrets", bearerAuth, hdr("Authorization", "Bearer "+secretA), nil, auth.ReasonInvalid},
		{"bearer empty configured secret never matches", bearerAuth, hdr("Authorization", "Bearer x"), sec(""), auth.ReasonInvalid},

		{"header ok", headerAuth, hdr("X-Relay-Key", secretA), sec(secretA), ""},
		{"header name case-insensitive", headerAuth, hdr("x-relay-key", secretA), sec(secretA), ""},
		{"header previous secret", headerAuth, hdr("X-Relay-Key", secretB), sec(secretA, secretB), ""},
		{"header wrong", headerAuth, hdr("X-Relay-Key", "wrong"), sec(secretA), auth.ReasonInvalid},
		{"header missing", headerAuth, hdr(), sec(secretA), auth.ReasonMissing},
		{"header empty value", headerAuth, hdr("X-Relay-Key", ""), sec(secretA), auth.ReasonMissing},
		{"header duplicated", headerAuth, hdr("X-Relay-Key", secretA, "X-Relay-Key", secretA), sec(secretA), auth.ReasonMalformed},
		{"header no name configured", domain.EndpointAuth{Mode: domain.AuthHeader}, hdr("X-Relay-Key", secretA), sec(secretA), auth.ReasonInvalid},

		{"unknown mode", domain.EndpointAuth{Mode: "none"}, hdr(), sec(secretA), auth.ReasonInvalid},
		{"empty mode", domain.EndpointAuth{}, hdr(), sec(secretA), auth.ReasonInvalid},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := auth.Verify(tc.auth, tc.header, nil, tc.valid, now)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Equal(t, tc.want, reasonOf(t, err))
		})
	}
}

func sign(key, ts string, body []byte) string {
	m := hmac.New(sha256.New, []byte(key))
	if ts != "" {
		m.Write([]byte(ts + ":"))
	}
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

func TestVerify_HMACKnownVectors(t *testing.T) {
	t.Parallel()
	// Independently computed with `openssl dgst -sha256 -hmac`.
	const (
		key         = "fake-hmac-secret-0001"
		body        = `{"status":"firing"}`
		sigNoTS     = "335b371e728dff9228592f061beeb2d9d809a62bdc5179c2226cebe89cb11d2b"
		sigWithTS   = "c4dc66a0decc2b9e663e9395b139154fa42abac22642ebbfda8fb3f56b6353f8"
		tsHeaderVal = "1700000000"
	)
	noTS := domain.EndpointAuth{Mode: domain.AuthHMAC}
	withTS := domain.EndpointAuth{Mode: domain.AuthHMAC, TimestampHeader: "X-Grafana-Alerting-Timestamp", ReplayWindow: time.Minute}

	require.NoError(t, auth.Verify(noTS, hdr(auth.DefaultSignatureHeader, sigNoTS), []byte(body), sec(key), now))
	require.NoError(t, auth.Verify(withTS,
		hdr(auth.DefaultSignatureHeader, sigWithTS, "X-Grafana-Alerting-Timestamp", tsHeaderVal),
		[]byte(body), sec(key), now))
	// The in-code helper agrees with the vectors.
	assert.Equal(t, sigNoTS, sign(key, "", []byte(body)))
	assert.Equal(t, sigWithTS, sign(key, tsHeaderVal, []byte(body)))
}

func TestVerify_HMAC(t *testing.T) {
	t.Parallel()
	body := []byte(`{"receiver":"x","alerts":[]}`)
	tsNow := strconv.FormatInt(now.Unix(), 10)
	tsOld := strconv.FormatInt(now.Add(-6*time.Minute).Unix(), 10)
	tsFuture := strconv.FormatInt(now.Add(6*time.Minute).Unix(), 10)
	tsEdge := strconv.FormatInt(now.Add(-5*time.Minute).Unix(), 10)

	plain := domain.EndpointAuth{Mode: domain.AuthHMAC}
	custom := domain.EndpointAuth{Mode: domain.AuthHMAC, SignatureHeader: "X-Sig", TimestampHeader: "X-Ts", ReplayWindow: 5 * time.Minute}
	defaultWindow := domain.EndpointAuth{Mode: domain.AuthHMAC, TimestampHeader: "X-Ts"} // ReplayWindow 0 -> 5m

	tests := []struct {
		name   string
		auth   domain.EndpointAuth
		header http.Header
		body   []byte
		valid  []secrets.Secret
		want   auth.Reason
	}{
		{"no timestamp ok", plain, hdr(auth.DefaultSignatureHeader, sign(secretA, "", body)), body, sec(secretA), ""},
		{"no timestamp: stale header ignored", plain, hdr(auth.DefaultSignatureHeader, sign(secretA, "", body), "X-Ts", tsOld), body, sec(secretA), ""},
		{"upper-case hex accepted", plain, hdr(auth.DefaultSignatureHeader, strings.ToUpper(sign(secretA, "", body))), body, sec(secretA), ""},
		{"renamed signature header ok", custom, hdr("X-Sig", sign(secretA, tsNow, body), "X-Ts", tsNow), body, sec(secretA), ""},
		{"timestamp edge of window ok", custom, hdr("X-Sig", sign(secretA, tsEdge, body), "X-Ts", tsEdge), body, sec(secretA), ""},
		{"default replay window ok", defaultWindow, hdr(auth.DefaultSignatureHeader, sign(secretA, tsNow, body), "X-Ts", tsNow), body, sec(secretA), ""},
		{"timestamp too old", custom, hdr("X-Sig", sign(secretA, tsOld, body), "X-Ts", tsOld), body, sec(secretA), auth.ReasonExpiredTimestamp},
		{"timestamp too far in the future", custom, hdr("X-Sig", sign(secretA, tsFuture, body), "X-Ts", tsFuture), body, sec(secretA), auth.ReasonExpiredTimestamp},
		{"default window enforced", defaultWindow, hdr(auth.DefaultSignatureHeader, sign(secretA, tsOld, body), "X-Ts", tsOld), body, sec(secretA), auth.ReasonExpiredTimestamp},
		{"stale timestamp with bad signature reports bad_signature", custom, hdr("X-Sig", sign("wrong-key-000000", tsOld, body), "X-Ts", tsOld), body, sec(secretA), auth.ReasonBadSignature},
		{"timestamp not signed", custom, hdr("X-Sig", sign(secretA, "", body), "X-Ts", tsNow), body, sec(secretA), auth.ReasonBadSignature},
		{"timestamp swapped after signing", custom, hdr("X-Sig", sign(secretA, tsOld, body), "X-Ts", tsNow), body, sec(secretA), auth.ReasonBadSignature},
		{"timestamp header required", custom, hdr("X-Sig", sign(secretA, tsNow, body)), body, sec(secretA), auth.ReasonMissing},
		{"timestamp not decimal", custom, hdr("X-Sig", sign(secretA, "12.5", body), "X-Ts", "12.5"), body, sec(secretA), auth.ReasonMalformed},
		{"timestamp with sign", custom, hdr("X-Sig", sign(secretA, "+1", body), "X-Ts", "+1"), body, sec(secretA), auth.ReasonMalformed},
		{"timestamp huge", custom, hdr("X-Sig", sign(secretA, "99999999999999999999", body), "X-Ts", "99999999999999999999"), body, sec(secretA), auth.ReasonMalformed},
		{"timestamp 18 digits far future", custom, hdr("X-Sig", sign(secretA, "999999999999999999", body), "X-Ts", "999999999999999999"), body, sec(secretA), auth.ReasonExpiredTimestamp},
		{"signature missing", plain, hdr(), body, sec(secretA), auth.ReasonMissing},
		{"signature not hex", plain, hdr(auth.DefaultSignatureHeader, "zz"+sign(secretA, "", body)[2:]), body, sec(secretA), auth.ReasonMalformed},
		{"sha256= prefix rejected", plain, hdr(auth.DefaultSignatureHeader, "sha256="+sign(secretA, "", body)), body, sec(secretA), auth.ReasonMalformed},
		{"signature too short", plain, hdr(auth.DefaultSignatureHeader, "abcd"), body, sec(secretA), auth.ReasonMalformed},
		{"signature duplicated", plain, hdr(auth.DefaultSignatureHeader, sign(secretA, "", body), auth.DefaultSignatureHeader, sign(secretA, "", body)), body, sec(secretA), auth.ReasonMalformed},
		{"body tampered", plain, hdr(auth.DefaultSignatureHeader, sign(secretA, "", body)), append(append([]byte{}, body...), ' '), sec(secretA), auth.ReasonBadSignature},
		{"wrong key", plain, hdr(auth.DefaultSignatureHeader, sign("some-other-key-0000", "", body)), body, sec(secretA), auth.ReasonBadSignature},
		{"nil body vs empty body", plain, hdr(auth.DefaultSignatureHeader, sign(secretA, "", nil)), nil, sec(secretA), ""},
		{"rotation: signed with previous", plain, hdr(auth.DefaultSignatureHeader, sign(secretB, "", body)), body, sec(secretA, secretB), ""},
		{"rotation: signed with primary", plain, hdr(auth.DefaultSignatureHeader, sign(secretA, "", body)), body, sec(secretA, secretB), ""},
		{"rotation: previous with timestamp", custom, hdr("X-Sig", sign(secretB, tsNow, body), "X-Ts", tsNow), body, sec(secretA, secretB), ""},
		{"rotation: previous dropped", plain, hdr(auth.DefaultSignatureHeader, sign(secretB, "", body)), body, sec(secretA), auth.ReasonBadSignature},
		{"no valid secrets", plain, hdr(auth.DefaultSignatureHeader, sign(secretA, "", body)), body, nil, auth.ReasonBadSignature},
		{"empty key never matches", plain, hdr(auth.DefaultSignatureHeader, sign("", "", body)), body, sec(""), auth.ReasonBadSignature},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := auth.Verify(tc.auth, tc.header, tc.body, tc.valid, now)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Equal(t, tc.want, reasonOf(t, err))
		})
	}
}

func TestVerify_ErrorsNeverContainSecrets(t *testing.T) {
	t.Parallel()
	err := auth.Verify(domain.EndpointAuth{Mode: domain.AuthBearer},
		hdr("Authorization", "Bearer presented-canary-value"), nil, sec(secretA), now)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "presented-canary-value")
	assert.NotContains(t, err.Error(), secretA)
}

func FuzzAuthHeader(f *testing.F) {
	for _, s := range []string{
		"", "Basic", "Basic ", "Basic " + base64.StdEncoding.EncodeToString([]byte("u:"+secretA)),
		"Bearer " + secretA, "bearer  " + secretA, "Bearer", "Bearer ", "Basic Zm9v", "Basic !!!",
		"Token abc", "\x00", "Bearer \xff\xfe", strings.Repeat("A", 4096),
	} {
		f.Add(s)
	}
	bearerAuth := domain.EndpointAuth{Mode: domain.AuthBearer}
	basicAuth := domain.EndpointAuth{Mode: domain.AuthBasic, Username: "u"}
	valid := sec(secretA, secretB)
	f.Fuzz(func(t *testing.T, v string) {
		h := http.Header{"Authorization": {v}}

		err := auth.Verify(bearerAuth, h, nil, valid, now)
		if err == nil {
			scheme, token, ok := strings.Cut(v, " ")
			token = strings.TrimLeft(token, " ")
			if !ok || !strings.EqualFold(scheme, "Bearer") || (token != secretA && token != secretB) {
				t.Fatalf("bearer accepted a header that does not carry a valid secret")
			}
		} else {
			var ae *auth.Error
			if !errors.As(err, &ae) || ae.Reason == "" {
				t.Fatalf("bearer returned a non-auth error: %T", err)
			}
		}

		err = auth.Verify(basicAuth, h, nil, valid, now)
		if err == nil {
			scheme, cred, ok := strings.Cut(v, " ")
			cred = strings.TrimLeft(cred, " ")
			if !ok || !strings.EqualFold(scheme, "Basic") {
				t.Fatalf("basic accepted a header without the Basic scheme")
			}
			raw, derr := base64.StdEncoding.DecodeString(cred)
			if derr != nil {
				raw, derr = base64.RawStdEncoding.DecodeString(cred)
			}
			if derr != nil {
				t.Fatalf("basic accepted undecodable credentials")
			}
			user, pass, _ := strings.Cut(string(raw), ":")
			if user != "u" || (pass != secretA && pass != secretB) {
				t.Fatalf("basic accepted wrong credentials")
			}
		} else {
			var ae *auth.Error
			if !errors.As(err, &ae) || ae.Reason == "" {
				t.Fatalf("basic returned a non-auth error: %T", err)
			}
		}
	})
}

func FuzzVerifyHMACHeaders(f *testing.F) {
	body := []byte(`{"a":1}`)
	f.Add(sign(secretA, "", body), "1700000000")
	f.Add("", "")
	f.Add("zz", "-1")
	a := domain.EndpointAuth{Mode: domain.AuthHMAC, TimestampHeader: "X-Ts", ReplayWindow: time.Minute}
	f.Fuzz(func(t *testing.T, sig, ts string) {
		h := http.Header{}
		h.Set(auth.DefaultSignatureHeader, sig)
		h.Set("X-Ts", ts)
		err := auth.Verify(a, h, body, sec(secretA), now)
		if err == nil && sig != sign(secretA, ts, body) && !strings.EqualFold(sig, sign(secretA, ts, body)) {
			t.Fatalf("hmac accepted a signature that does not match")
		}
	})
}
