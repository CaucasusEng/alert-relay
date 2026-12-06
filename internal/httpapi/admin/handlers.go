package admin

import (
	"net/http"

	"github.com/NoobforAl/alert-relay/internal/adminauth"
	"github.com/NoobforAl/alert-relay/internal/service"
)

const defaultGraceSeconds = 86400

func (h *handler) meta(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, h.svc.Meta())
}

// --- endpoints ---------------------------------------------------------

func (h *handler) listEndpoints(w http.ResponseWriter, r *http.Request) {
	items, err := h.svc.ListEndpoints(r.Context(), h.baseURL(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, service.Page[service.EndpointView]{Items: items})
}

func (h *handler) createEndpoint(w http.ResponseWriter, r *http.Request) {
	var in service.EndpointCreate
	if !h.decode(w, r, &in, false) {
		return
	}
	view, secret, err := h.svc.CreateEndpoint(r.Context(), in, h.baseURL(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, struct {
		Endpoint service.EndpointView `json:"endpoint"`
		Secret   string               `json:"secret"`
	}{view, secret})
}

func (h *handler) getEndpoint(w http.ResponseWriter, r *http.Request) {
	view, err := h.svc.GetEndpoint(r.Context(), r.PathValue("id"), h.baseURL(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h *handler) patchEndpoint(w http.ResponseWriter, r *http.Request) {
	var in service.EndpointPatch
	if !h.decode(w, r, &in, false) {
		return
	}
	view, err := h.svc.PatchEndpoint(r.Context(), r.PathValue("id"), in, h.baseURL(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h *handler) deleteEndpoint(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.DeleteEndpoint(r.Context(), r.PathValue("id")); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) rotateSecret(w http.ResponseWriter, r *http.Request) {
	var in struct {
		GraceSeconds *int `json:"grace_seconds"`
	}
	if !h.decode(w, r, &in, true) {
		return
	}
	grace := defaultGraceSeconds
	if in.GraceSeconds != nil {
		grace = *in.GraceSeconds
	}
	res, err := h.svc.RotateSecret(r.Context(), r.PathValue("id"), grace)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *handler) finishRotation(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.FinishRotation(r.Context(), r.PathValue("id")); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) setup(w http.ResponseWriter, r *http.Request) {
	view, err := h.svc.SetupGuide(r.Context(), r.PathValue("id"), h.baseURL(r), r.URL.Query().Get("source"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h *handler) testSend(w http.ResponseWriter, r *http.Request) {
	var in service.TestSendRequest
	if !h.decode(w, r, &in, true) {
		return
	}
	res, err := h.svc.TestSend(r.Context(), r.PathValue("id"), in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

// --- rules -------------------------------------------------------------

func (h *handler) listRules(w http.ResponseWriter, r *http.Request) {
	items, err := h.svc.ListRules(r.Context(), r.PathValue("id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, service.Page[service.RuleView]{Items: items})
}

func (h *handler) createRule(w http.ResponseWriter, r *http.Request) {
	var in service.RuleInput
	if !h.decode(w, r, &in, false) {
		return
	}
	view, err := h.svc.CreateRule(r.Context(), r.PathValue("id"), in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, view)
}

func (h *handler) reorderRules(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RuleIDs []string `json:"rule_ids"`
	}
	if !h.decode(w, r, &in, false) {
		return
	}
	items, err := h.svc.ReorderRules(r.Context(), r.PathValue("id"), in.RuleIDs)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, service.Page[service.RuleView]{Items: items})
}

func (h *handler) getRule(w http.ResponseWriter, r *http.Request) {
	view, err := h.svc.GetRule(r.Context(), r.PathValue("id"), r.PathValue("rule_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h *handler) replaceRule(w http.ResponseWriter, r *http.Request) {
	var in service.RuleInput
	if !h.decode(w, r, &in, false) {
		return
	}
	view, err := h.svc.ReplaceRule(r.Context(), r.PathValue("id"), r.PathValue("rule_id"), in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h *handler) deleteRule(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.DeleteRule(r.Context(), r.PathValue("id"), r.PathValue("rule_id")); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- connections -------------------------------------------------------

func (h *handler) listConnections(w http.ResponseWriter, r *http.Request) {
	items, err := h.svc.ListConnections(r.Context(), r.URL.Query().Get("provider"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, service.Page[service.ConnectionView]{Items: items})
}

func (h *handler) createConnection(w http.ResponseWriter, r *http.Request) {
	var in service.ConnectionCreate
	if !h.decode(w, r, &in, false) {
		return
	}
	view, err := h.svc.CreateConnection(r.Context(), in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, view)
}

func (h *handler) getConnection(w http.ResponseWriter, r *http.Request) {
	view, err := h.svc.GetConnection(r.Context(), r.PathValue("id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h *handler) patchConnection(w http.ResponseWriter, r *http.Request) {
	var in service.ConnectionPatch
	if !h.decode(w, r, &in, false) {
		return
	}
	view, err := h.svc.PatchConnection(r.Context(), r.PathValue("id"), in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h *handler) deleteConnection(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.DeleteConnection(r.Context(), r.PathValue("id")); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) setConnectionSecret(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Secret string `json:"secret"`
	}
	if !h.decode(w, r, &in, false) {
		return
	}
	view, err := h.svc.SetConnectionSecret(r.Context(), r.PathValue("id"), in.Secret)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h *handler) verifyConnection(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.VerifyConnection(r.Context(), r.PathValue("id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// listDestinations feeds the destination picker (Telegram chats, WhatsApp
// people and groups). refresh=1 asks for a fresh listing; the service throttles it.
func (h *handler) listDestinations(w http.ResponseWriter, r *http.Request) {
	qp := r.URL.Query()
	refresh := false
	switch qp.Get("refresh") {
	case "", "0", "false":
	case "1", "true":
		refresh = true
	default:
		h.fail(w, r, service.ValidationError(map[string]string{"refresh": "must be 1 or 0"}))
		return
	}
	res, err := h.svc.ListDestinations(r.Context(), service.DestinationQuery{
		Service:      qp.Get("service"),
		ConnectionID: qp.Get("connection_id"),
		Q:            qp.Get("q"),
		Refresh:      refresh,
	})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// --- preview, templates, samples ---------------------------------------

func (h *handler) preview(w http.ResponseWriter, r *http.Request) {
	key := "anon"
	if p, ok := adminauth.PrincipalFrom(r.Context()); ok {
		key = p.SessionID
	}
	if ok, wait := h.previews.TakeDefault(key); !ok {
		w.Header().Set("Retry-After", retryAfterSeconds(wait))
		h.writeError(w, r, http.StatusTooManyRequests, "rate_limited", "too many preview requests", nil)
		return
	}
	var in service.PreviewRequest
	if !h.decode(w, r, &in, false) {
		return
	}
	res, err := h.svc.Preview(r.Context(), in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *handler) validateTemplate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Template   string `json:"template"`
		EndpointID string `json:"endpoint_id"`
		Source     string `json:"source"`
	}
	if !h.decode(w, r, &in, false) {
		return
	}
	res, err := h.svc.ValidateTemplateFor(r.Context(), in.Template, in.EndpointID, in.Source)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *handler) defaultTemplate(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	text, err := h.svc.DefaultTemplate(q.Get("service"), q.Get("source"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Service  string `json:"service"`
		Source   string `json:"source"`
		Template string `json:"template"`
	}{q.Get("service"), q.Get("source"), text})
}

func (h *handler) listSamples(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, service.Page[service.SampleInfo]{Items: h.svc.ListSamples()})
}

func (h *handler) getSample(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.GetSample(r.PathValue("source") + "/" + r.PathValue("name"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// --- logs and status ---------------------------------------------------

func (h *handler) listDeliveries(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.ListDeliveries(r.Context(), h.listParams(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *handler) getDelivery(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.GetDelivery(r.Context(), r.PathValue("id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *handler) retryDelivery(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.RetryDelivery(r.Context(), r.PathValue("id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *handler) cancelDelivery(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.CancelDelivery(r.Context(), r.PathValue("id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *handler) listRequests(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.ListRequests(r.Context(), h.listParams(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *handler) getRequest(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.GetRequest(r.Context(), r.PathValue("id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *handler) dashboard(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.Dashboard(r.Context(), r.URL.Query().Get("window"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *handler) systemStatus(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.Status(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
