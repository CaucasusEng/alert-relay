package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/pipeline"
	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/tags"
)

// SnippetView is one copyable block of a setup guide.
type SnippetView struct {
	Title    string `json:"title"`
	Language string `json:"language"`
	Content  string `json:"content"`
}

// GuideView is the setup guide of one source.
type GuideView struct {
	Source   string        `json:"source"`
	Title    string        `json:"title"`
	Steps    []string      `json:"steps"`
	Snippets []SnippetView `json:"snippets"`
}

// SetupView is the body of GET /api/v1/endpoints/{id}/setup.
type SetupView struct {
	URL               string      `json:"url"`
	Method            string      `json:"method"`
	Auth              AuthInput   `json:"auth"`
	SecretPlaceholder string      `json:"secret_placeholder"`
	Notes             []string    `json:"notes"`
	Warnings          []Warning   `json:"warnings"`
	Guides            []GuideView `json:"guides"`
}

// SetupGuide builds the sender configuration help of an endpoint. The stored
// secret is never included: guides carry the literal placeholder. sourceName
// optionally narrows the guides to one source.
func (s *Service) SetupGuide(ctx context.Context, id, baseURL, sourceName string) (SetupView, error) {
	ep, err := s.endpoint(ctx, id)
	if err != nil {
		return SetupView{}, err
	}
	url := EndpointURL(baseURL, ep)
	var names []domain.SourceKind
	switch {
	case sourceName != "":
		sk := domain.SourceKind(sourceName)
		if _, ok := s.d.Sources.Get(sk); !ok {
			return SetupView{}, ValidationError(map[string]string{"source": "must be a registered source"})
		}
		names = []domain.SourceKind{sk}
	case ep.Source == domain.SourceAuto:
		names = s.d.Sources.Names()
	default:
		names = []domain.SourceKind{ep.Source}
	}
	view := SetupView{
		URL: url, Method: http.MethodPost, Auth: authFromDomain(ep.Auth),
		SecretPlaceholder: source.SecretPlaceholder, Notes: []string{}, Guides: []GuideView{},
		Warnings: authWarnings(ep.Auth),
	}
	for _, n := range names {
		src, ok := s.d.Sources.Get(n)
		if !ok {
			continue
		}
		g, ok := src.(source.Guided)
		if !ok {
			continue
		}
		guide := g.SetupGuide(url, ep.Auth)
		gv := GuideView{Source: string(n), Title: guide.Title, Steps: nonNil(guide.Steps), Snippets: []SnippetView{}}
		for _, sn := range guide.Snippets {
			gv.Snippets = append(gv.Snippets, SnippetView{Title: sn.Title, Language: sn.Language, Content: sn.Content})
		}
		step, snips := tagsGuide(url)
		gv.Steps = append(gv.Steps, step)
		gv.Snippets = append(gv.Snippets, snips...)
		view.Guides = append(view.Guides, gv)
	}
	for _, g := range view.Guides {
		if g.Source == string(domain.SourceAlertmanager) {
			view.Notes = append(view.Notes,
				"With Alertmanager a 4xx response (wrong secret) drops that notification; only 5xx is retried.")
			break
		}
	}
	view.Notes = append(view.Notes, "Set server.public_url so this URL is correct behind a proxy.")
	return view, nil
}

func nonNil(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

// TestSendRequest is the body of POST /api/v1/endpoints/{id}/test.
type TestSendRequest struct {
	Sample  string          `json:"sample"`
	Payload json.RawMessage `json:"payload"`
	// Tags are extra webhook tags for this test, on top of the endpoint defaults
	// (they win over them, like URL args do).
	Tags map[string]string `json:"tags"`
}

// TestSendResult is the 202 body of a test send.
type TestSendResult struct {
	RequestID   string   `json:"request_id"`
	DeliveryIDs []string `json:"delivery_ids"`
}

// TestSend runs the real pipeline with Test=true: the payload is routed,
// rendered and enqueued for actual delivery, bypassing idempotency and repeat
// suppression.
func (s *Service) TestSend(ctx context.Context, id string, in TestSendRequest) (TestSendResult, error) {
	ep, err := s.endpoint(ctx, id)
	if err != nil {
		return TestSendResult{}, err
	}
	if _, _, ok := s.providerFor(ep.Service); !ok {
		return TestSendResult{}, Conflict("provider disabled", map[string]string{"service": "provider disabled"})
	}
	sample := in.Sample
	if sample == "" && len(strings.TrimSpace(string(in.Payload))) == 0 {
		sample = s.defaultSample(ep)
		if sample == "" {
			return TestSendResult{}, ValidationError(map[string]string{"sample": "no sample available for this endpoint"})
		}
	}
	input, ierr := s.resolveInput(ctx, in.Payload, sample, "")
	if ierr != nil {
		return TestSendResult{}, ierr
	}
	effTags, terr := testTags(ep, in.Tags)
	if terr != nil {
		return TestSendResult{}, terr
	}
	reqID := domain.NewID()
	out, err := s.d.Pipeline.Handle(ctx, pipeline.Request{
		RequestID: reqID, Endpoint: ep, Header: input.header, Body: input.body,
		RemoteIP: "admin", Method: http.MethodPost, ReceivedAt: s.now(), Test: true, Tags: effTags,
	})
	if err != nil {
		switch {
		case errors.Is(err, pipeline.ErrUnrecognized):
			return TestSendResult{}, parseError(source.ErrUnrecognized)
		case errors.Is(err, pipeline.ErrInvalidPayload):
			return TestSendResult{}, ValidationError(map[string]string{"payload": "not a valid alert payload"})
		case errors.Is(err, pipeline.ErrBackpressure), errors.Is(err, pipeline.ErrTransient):
			return TestSendResult{}, Unavailable(err)
		}
		return TestSendResult{}, Internal(err)
	}
	ids := out.DeliveryIDs
	if ids == nil {
		ids = []string{}
	}
	s.log.Info("test send queued", "endpoint_id", ep.ID, "request_id", reqID, "deliveries", len(ids))
	return TestSendResult{RequestID: reqID, DeliveryIDs: ids}, nil
}

// defaultSample picks the firing fixture of the endpoint's source (for auto,
// the first registered source that has one).
func (s *Service) defaultSample(ep domain.Endpoint) string {
	names := []domain.SourceKind{ep.Source}
	if ep.Source == domain.SourceAuto {
		names = s.d.Sources.Names()
	}
	for _, n := range names {
		src, ok := s.d.Sources.Get(n)
		if !ok {
			continue
		}
		for _, f := range src.SampleFixtures() {
			if strings.HasSuffix(f.Name, "firing") {
				return f.Name
			}
		}
	}
	return ""
}

// testTags merges the endpoint default tags with the tags of a test send. The
// extra tags are validated strictly (an admin gets an error, not a silent drop).
func testTags(ep domain.Endpoint, extra map[string]string) (map[string]string, error) {
	if len(extra) == 0 {
		return ep.Tags, nil
	}
	fe := fieldErrors{}
	validateTags(extra, fe)
	if len(fe) > 0 {
		return nil, ValidationError(fe)
	}
	clean, _ := tags.Validate(extra)
	q := url.Values{}
	for k, v := range clean {
		q.Set(k, v)
	}
	eff, _ := tags.Merge(ep.Tags, q, nil)
	return eff, nil
}

// tagsGuide is the generic, source-independent "Tags (optional)" block of a
// setup guide: one plain-language step plus a URL-args and a header example.
func tagsGuide(webhookURL string) (step string, snippets []SnippetView) {
	step = "Tags (optional): attach your own small labels to every alert this sender posts, for example env=prod or team=db. " +
		"Either add them to the URL as args (see the first example below) or, if the sender can add headers, send one header per tag (second example). " +
		"Tags then show up in message templates as {{ .Tags.env }} and in routing rules as tag.env. " +
		"Do not put secrets in tags: they appear in logs and in the messages sent to your chat."
	return step, []SnippetView{
		{
			Title:    "Tags as URL args",
			Language: "text",
			Content:  webhookURL + "?env=prod&team=db",
		},
		{
			Title:    "Tags as headers",
			Language: "text",
			Content:  tags.HeaderPrefix + "Env: prod\n" + tags.HeaderPrefix + "Team: db",
		},
	}
}
