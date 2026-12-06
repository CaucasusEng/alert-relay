package service

import (
	"context"
	"encoding/json"
	"maps"
	"sort"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/queue"
	"github.com/NoobforAl/alert-relay/internal/render/defaults"
	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// FieldView describes one destination config field for the admin UI form.
type FieldView struct {
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Type     string   `json:"type"`
	Required bool     `json:"required"`
	Enum     []string `json:"enum"`
	Default  string   `json:"default"`
	Help     string   `json:"help"`
}

// ProviderMeta is one enabled provider in /meta.
type ProviderMeta struct {
	Name             string            `json:"name"`
	DisplayName      string            `json:"display_name"`
	NeedsConnection  bool              `json:"needs_connection"`
	MaxMessageLength int               `json:"max_message_length"`
	Fields           []FieldView       `json:"fields"`
	DefaultTemplates map[string]string `json:"default_templates"`
	// StarterTemplates lists the ready-made templates (minimal, standard,
	// detailed) per source name, for the "Start from" picker.
	StarterTemplates map[string][]StarterView `json:"starter_templates"`
}

// StarterView is one starter template of /meta.
type StarterView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Template    string `json:"template"`
}

func starterViews(provider, source string) []StarterView {
	out := []StarterView{}
	for _, st := range defaults.Starters(provider, source) {
		out = append(out, StarterView{ID: st.ID, Name: st.Name, Description: st.Description, Template: st.Template})
	}
	return out
}

// SourceMeta is one registered source in /meta.
type SourceMeta struct {
	Name    string   `json:"name"`
	Samples []string `json:"samples"`
	Guided  bool     `json:"guided"`
}

// LimitsView is the limits block of /meta.
type LimitsView struct {
	MaxBodyBytes     int `json:"max_body_bytes"`
	MaxTemplateBytes int `json:"max_template_bytes"`
	MaxAlerts        int `json:"max_alerts"`
	MaxRulesPerEP    int `json:"max_rules_per_endpoint"`
}

// BuildView is the build info block.
type BuildView struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	GoVersion string `json:"go_version"`
}

// Meta is the body of GET /api/v1/meta.
type Meta struct {
	Providers       []ProviderMeta `json:"providers"`
	Sources         []SourceMeta   `json:"sources"`
	AuthModes       []string       `json:"auth_modes"`
	Dialects        []string       `json:"dialects"`
	Limits          LimitsView     `json:"limits"`
	Build           BuildView      `json:"build"`
	WhatsAppEnabled bool           `json:"whatsapp_enabled"`
}

func fieldViews(m provider.Meta) []FieldView {
	out := make([]FieldView, 0, len(m.Fields))
	for _, f := range m.Fields {
		enum := f.Enum
		if enum == nil {
			enum = []string{}
		}
		out = append(out, FieldView{Key: f.Key, Label: f.Label, Type: f.Type, Required: f.Required, Enum: enum, Default: f.Default, Help: f.Help})
	}
	return out
}

// Meta returns providers (with field specs and default templates), sources,
// dialects, limits and build info.
func (s *Service) Meta() Meta {
	srcNames := s.d.Sources.Names()
	m := Meta{
		Providers: []ProviderMeta{},
		Sources:   make([]SourceMeta, 0, len(srcNames)),
		AuthModes: []string{string(domain.AuthBasic), string(domain.AuthBearer), string(domain.AuthHeader), string(domain.AuthHMAC)},
		Dialects: []string{string(domain.DialectPlain), string(domain.DialectTelegramHTML),
			string(domain.DialectTelegramMDV2), string(domain.DialectWhatsApp), string(domain.DialectCustom)},
		Limits: LimitsView{
			MaxBodyBytes: s.d.Limits.MaxBodyBytes, MaxTemplateBytes: s.d.Limits.MaxTemplateBytes,
			MaxAlerts: s.d.Limits.MaxAlerts, MaxRulesPerEP: MaxRulesPerEndpoint,
		},
		Build: BuildView{Version: s.d.Build.Version, Commit: s.d.Build.Commit, GoVersion: s.d.Build.GoVersion},
	}
	for _, name := range s.d.Providers.Names() {
		p, ok := s.d.Providers.Get(name)
		if !ok {
			continue
		}
		pm, _ := s.d.Providers.Meta(name)
		defTemplates := make(map[string]string, len(srcNames))
		starters := make(map[string][]StarterView, len(srcNames)+1)
		for _, sn := range srcNames {
			defTemplates[string(sn)] = p.DefaultTemplate(sn)
			starters[string(sn)] = starterViews(name, string(sn))
		}
		starters[string(domain.SourceAuto)] = starterViews(name, string(domain.SourceAuto))
		m.Providers = append(m.Providers, ProviderMeta{
			Name: name, DisplayName: pm.DisplayName, NeedsConnection: pm.NeedsConnection,
			MaxMessageLength: p.MaxMessageLength(), Fields: fieldViews(pm), DefaultTemplates: defTemplates,
			StarterTemplates: starters,
		})
		if name == "whatsapp" {
			m.WhatsAppEnabled = true
		}
	}
	for _, sn := range srcNames {
		src, ok := s.d.Sources.Get(sn)
		if !ok {
			continue
		}
		sm := SourceMeta{Name: string(sn), Samples: []string{}}
		for _, f := range src.SampleFixtures() {
			sm.Samples = append(sm.Samples, f.Name)
		}
		_, sm.Guided = src.(source.Guided)
		m.Sources = append(m.Sources, sm)
	}
	sort.Slice(m.Sources, func(i, j int) bool { return m.Sources[i].Name < m.Sources[j].Name })
	return m
}

// SampleInfo lists one shipped fixture.
type SampleInfo struct {
	Name        string `json:"name"`
	Source      string `json:"source"`
	Description string `json:"description"`
}

// SampleDetail is one fixture with its body.
type SampleDetail struct {
	SampleInfo
	Payload json.RawMessage `json:"payload"`
}

// ListSamples lists every fixture of every registered source.
func (s *Service) ListSamples() []SampleInfo {
	out := []SampleInfo{}
	for _, sn := range s.d.Sources.Names() {
		src, ok := s.d.Sources.Get(sn)
		if !ok {
			continue
		}
		for _, f := range src.SampleFixtures() {
			out = append(out, SampleInfo{Name: f.Name, Source: string(sn), Description: f.Description})
		}
	}
	return out
}

// GetSample returns a fixture by its "<source>/<name>" id.
func (s *Service) GetSample(name string) (SampleDetail, error) {
	f, ok := s.fixture(name)
	if !ok {
		return SampleDetail{}, NotFound("sample")
	}
	src, _, _ := strings.Cut(f.Name, "/")
	body := json.RawMessage(f.Body)
	if !json.Valid(body) {
		quoted, _ := json.Marshal(string(f.Body))
		body = quoted
	}
	return SampleDetail{Name: f.Name, Source: src, Description: f.Description, Payload: body}, nil
}

// QueueView is the queue block of /system/status.
type QueueView struct {
	Depth                  int64 `json:"depth"`
	Pending                int64 `json:"pending"`
	Leased                 int64 `json:"leased"`
	Dead                   int64 `json:"dead"`
	OldestPendingAgeSecond int64 `json:"oldest_pending_age_seconds"`
	WorkersHealthy         bool  `json:"workers_healthy"`
	// Backend describes the dispatch backend (queue.driver). It is always set
	// when the status comes from a running queue engine.
	Backend *QueueBackendView `json:"backend,omitempty"`
}

// QueueBackendView is the dispatch backend in /system/status. With the Redis
// backend, Up=false means Redis is unreachable and the database is polled
// instead (nothing is lost; deliveries just rely on database polling).
type QueueBackendView struct {
	Driver string  `json:"driver"` // "local" | "redis"
	Up     bool    `json:"up"`
	Detail string  `json:"detail"` // sanitised last error while down
	Since  *string `json:"since"`  // when Up last changed (Redis only)
}

// ProviderStatusView is one provider in /system/status.
type ProviderStatusView struct {
	Name   string            `json:"name"`
	State  string            `json:"state"`
	Detail string            `json:"detail"`
	Since  *string           `json:"since"`
	Info   map[string]string `json:"info"`
}

// DatabaseView is the database block of /system/status.
type DatabaseView struct {
	Driver string `json:"driver"`
	OK     bool   `json:"ok"`
}

// SystemStatus is the body of GET /api/v1/system/status.
type SystemStatus struct {
	Queue         QueueView            `json:"queue"`
	Providers     []ProviderStatusView `json:"providers"`
	Database      DatabaseView         `json:"database"`
	Version       string               `json:"version"`
	Commit        string               `json:"commit"`
	GoVersion     string               `json:"go_version"`
	UptimeSeconds int64                `json:"uptime_seconds"`
	Time          string               `json:"time"`
}

// Status reports queue stats, provider states, database driver and uptime.
// Provider connectivity never makes the call fail.
func (s *Service) Status(ctx context.Context) (SystemStatus, error) {
	now := s.now()
	st := SystemStatus{
		Providers: []ProviderStatusView{}, Version: s.d.Build.Version, Commit: s.d.Build.Commit,
		GoVersion: s.d.Build.GoVersion, Time: rfc3339(now),
		Database: DatabaseView{Driver: s.d.Store.Dialect()},
	}
	if !s.d.StartedAt.IsZero() {
		st.UptimeSeconds = int64(now.Sub(s.d.StartedAt.UTC()).Seconds())
	}
	pctx, cancel := context.WithTimeout(ctx, time.Second)
	st.Database.OK = s.d.Store.Ping(pctx) == nil
	cancel()
	if s.d.Queue != nil {
		st.Queue.Depth = s.d.Queue.Depth()
		st.Queue.WorkersHealthy = s.d.Queue.Healthy()
		if b, ok := s.d.Queue.(interface{ BackendStatus() queue.BackendStatus }); ok {
			bs := b.BackendStatus()
			v := &QueueBackendView{Driver: bs.Driver, Up: bs.Up, Detail: bs.Detail}
			if !bs.Since.IsZero() {
				since := rfc3339(bs.Since)
				v.Since = &since
			}
			st.Queue.Backend = v
		}
	}
	if qs, err := s.d.Store.Outbox().Stats(ctx); err == nil {
		fillQueue(&st.Queue, qs, now)
	} else if !st.Database.OK {
		return SystemStatus{}, Unavailable(err)
	}
	for _, name := range s.d.Providers.Names() {
		p, ok := s.d.Providers.Get(name)
		if !ok {
			continue
		}
		ps := ProviderStatusView{Name: name, State: "ok", Info: map[string]string{}}
		if lc, ok := p.(provider.Lifecycle); ok {
			status := lc.Status()
			ps.State, ps.Detail, ps.Since = status.State, status.Detail, rfc3339Ptr(status.Since)
			maps.Copy(ps.Info, status.Info)
		}
		st.Providers = append(st.Providers, ps)
	}
	return st, nil
}

func fillQueue(q *QueueView, qs store.QueueStats, now time.Time) {
	q.Pending, q.Leased, q.Dead = qs.Pending, qs.Leased, qs.Dead
	if !qs.OldestPendingAt.IsZero() && now.After(qs.OldestPendingAt) {
		q.OldestPendingAgeSecond = int64(now.Sub(qs.OldestPendingAt).Seconds())
	}
}
