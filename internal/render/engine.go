package render

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"text/template"
	"text/template/parse"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// Options configures an Engine. Zero fields take the defaults.
type Options struct {
	Timeout          time.Duration  // render.timeout, whole Render call; default 500ms
	MaxTemplateBytes int            // render.max_template_bytes; default 16384
	MaxOutputBytes   int            // render.max_output_bytes; default 65536
	MaxSteps         int            // render.max_steps; default 200000
	MaxConcurrency   int            // render.max_concurrency; default 8
	CacheSize        int            // parsed-template LRU entries; default 256
	Location         *time.Location // render.timezone; nil = UTC
	DisableEmoji     bool           // render.emoji=false
	Now              func() time.Time
}

func (o Options) withDefaults() Options {
	if o.Timeout <= 0 {
		o.Timeout = 500 * time.Millisecond
	}
	if o.MaxTemplateBytes <= 0 {
		o.MaxTemplateBytes = 16 << 10
	}
	if o.MaxOutputBytes <= 0 {
		o.MaxOutputBytes = 64 << 10
	}
	if o.MaxSteps <= 0 {
		o.MaxSteps = 200000
	}
	if o.MaxConcurrency <= 0 {
		o.MaxConcurrency = 8
	}
	if o.CacheSize <= 0 {
		o.CacheSize = 256
	}
	if o.Location == nil {
		o.Location = time.UTC
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// fallbackTemplate is the built-in minimal template. Literal text
// is written as string actions so that it passes the dialect escaper (MarkdownV2
// needs the "." and "-" escaped); the output is identical for the other
// dialects.
const fallbackTemplate = `{{ statusEmoji .Status }} {{ .Title }}
{{ range .Alerts }}{{ "- " }}{{ .Status }}: {{ .Name }}
{{ end }}{{ if .More }}{{ "... and " }}{{ .More }} more
{{ end }}{{ "(custom template failed; default message used)" }}`

var (
	// parseFuncs holds every helper; only the names matter at parse time.
	parseFuncs = (&execState{}).funcMap()
	// rewriteNodes are the parsed _out command and _tick action that the tree
	// rewrite copies.
	rewriteOut, rewriteTick = mustHelperNodes()

	parseMsgRE = regexp.MustCompile(`^template: t:\d+(:\d+)?: `)
)

func mustHelperNodes() (*parse.CommandNode, *parse.ActionNode) {
	out, tick, err := helperNodes(parseFuncs)
	if err != nil {
		panic("render: " + err.Error()) // programmer error at construction
	}
	return out, tick
}

// engine is the default Engine.
type engine struct {
	opts  Options
	cache *lruCache
	sem   chan struct{}
	zones sync.Map // IANA name -> *time.Location (nil for unknown)
	nzone atomic.Int32
}

// NewEngine returns an Engine configured by o.
func NewEngine(o Options) Engine {
	return newEngine(o)
}

func newEngine(o Options) *engine {
	o = o.withDefaults()
	return &engine{
		opts:  o,
		cache: newLRU(o.CacheSize),
		sem:   make(chan struct{}, o.MaxConcurrency),
	}
}

// entry is one parsed, checked and rewritten template.
type entry struct {
	tmpl        *template.Template
	refsMore    bool // references .More, .Hidden or .Truncated
	refsCompact bool
	warnings    []Warning // lint findings
	uses        []keyUse  // label, annotation and tag keys the template reads
	err         error     // cached failure
}

// ------------------------------------------------------------------- LRU cache

type lruCache struct {
	mu  sync.Mutex
	cap int
	ll  *list.List
	m   map[[32]byte]*list.Element
}

type lruItem struct {
	key [32]byte
	val *entry
}

func newLRU(capacity int) *lruCache {
	return &lruCache{cap: capacity, ll: list.New(), m: make(map[[32]byte]*list.Element, capacity)}
}

func (c *lruCache) get(k [32]byte) (*entry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.m[k]
	if !ok {
		return nil, false
	}
	c.ll.MoveToFront(el)
	item, _ := el.Value.(*lruItem)
	return item.val, true
}

func (c *lruCache) put(k [32]byte, v *entry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.m[k]; ok {
		c.ll.MoveToFront(el)
		item, _ := el.Value.(*lruItem)
		item.val = v
		return
	}
	c.m[k] = c.ll.PushFront(&lruItem{key: k, val: v})
	for c.ll.Len() > c.cap {
		last := c.ll.Back()
		item, _ := last.Value.(*lruItem)
		delete(c.m, item.key)
		c.ll.Remove(last)
	}
}

func (c *lruCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ll.Len()
}

// ------------------------------------------------------------------- compile

// compile returns the cached parsed form of src, building it on a miss.
func (e *engine) compile(src string) (*entry, error) {
	if src == "" {
		return nil, &TemplateError{Kind: ErrParse, Detail: "empty template"}
	}
	if len(src) > e.opts.MaxTemplateBytes {
		return nil, &TemplateError{Kind: ErrForbidden, Detail: fmt.Sprintf("template is larger than %d bytes", e.opts.MaxTemplateBytes)}
	}
	key := sha256.Sum256([]byte(src))
	if ent, ok := e.cache.get(key); ok {
		return ent, ent.err
	}
	ent := build(src)
	e.cache.put(key, ent)
	return ent, ent.err
}

// build parses src, runs the static checks and rewrites the tree.
func build(src string) *entry {
	t, err := template.New("t").Funcs(parseFuncs).Option("missingkey=zero").Parse(src)
	if err != nil {
		msg := err.Error()
		return &entry{err: &TemplateError{
			Kind:   ErrParse,
			Line:   lineFromMessage(msg),
			Detail: parseMsgRE.ReplaceAllString(msg, ""),
			Cause:  err,
		}}
	}
	if t.Tree == nil || t.Root == nil {
		return &entry{err: &TemplateError{Kind: ErrParse, Detail: "empty parse tree"}}
	}
	if len(t.Templates()) > 1 {
		line := 0
		if loc := defineRE.FindStringIndex(src); loc != nil {
			line = lineAt(src, loc[0])
		}
		return &entry{err: &TemplateError{Kind: ErrForbidden, Line: line, Detail: "template, define and block are not allowed"}}
	}
	sc := &scan{src: src, refs: map[string]bool{}}
	sc.node(t.Root, 0)
	if sc.err != nil {
		return &entry{err: sc.err}
	}
	uses := analyze(src, t.Root)
	rewriter{out: rewriteOut, tick: rewriteTick}.list(t.Root)

	ent := &entry{
		uses:        uses,
		tmpl:        t,
		refsMore:    sc.refs["More"] || sc.refs["Hidden"] || sc.refs["Truncated"],
		refsCompact: sc.refs["Compact"],
	}
	if !ent.refsMore {
		ent.warnings = append(ent.warnings, Warning{Code: "no_more_ref",
			Message: "template never prints .More; a footer is appended when alerts are hidden"})
	}
	if sc.deepLine > 0 {
		ent.warnings = append(ent.warnings, Warning{Code: "nesting_deep",
			Message: "range is nested three levels deep (the maximum)", Line: sc.deepLine})
	}
	for _, line := range sc.rawLines {
		ent.warnings = append(ent.warnings, Warning{Code: "raw_on_data",
			Message: "raw passes its argument through unescaped; use it for literals only", Line: line})
	}
	if !ent.refsCompact {
		ent.warnings = append(ent.warnings, Warning{Code: "unused_compact",
			Message: "template does not use .Compact; the compact fitting pass is skipped"})
	}
	return ent
}

// location resolves an IANA zone name for dateIn; nil when unknown.
func (e *engine) location(name string) *time.Location {
	if name == "" || len(name) > 64 || name == "Local" {
		return nil
	}
	for _, r := range name {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/_+-", r)
		if !ok {
			return nil
		}
	}
	if v, ok := e.zones.Load(name); ok {
		loc, _ := v.(*time.Location)
		return loc
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		loc = nil
	}
	if e.nzone.Add(1) <= 512 {
		e.zones.Store(name, loc)
	}
	return loc
}

// ------------------------------------------------------------------ execution

// limitedWriter enforces the output cap and the deadline on every write.
type limitedWriter struct {
	ctx context.Context
	buf bytes.Buffer
	max int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if w.ctx.Err() != nil {
		return 0, errTick
	}
	if w.buf.Len()+len(p) > w.max {
		return 0, ErrOutputTooLarge
	}
	return w.buf.Write(p)
}

// timeoutErr maps a finished context to the error Render returns.
func timeoutErr(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return fmt.Errorf("render: %w", ctx.Err())
	}
	return fmt.Errorf("%w: deadline exceeded", ErrTimeout)
}

// mapExecErr turns an execution failure into the documented error kinds.
func mapExecErr(err error) error {
	var te *TemplateError
	switch {
	case errors.Is(err, ErrOutputTooLarge):
		return ErrOutputTooLarge
	case errors.Is(err, ErrTimeout):
		return err
	case errors.As(err, &te):
		return te
	}
	return execError(err)
}

// run executes tmpl in its own goroutine under ctx and returns the output. An
// execution that outlives the deadline is abandoned and keeps its concurrency
// slot until it returns.
func (e *engine) run(ctx context.Context, tmpl *template.Template, data Data) (string, error) {
	select {
	case e.sem <- struct{}{}:
	case <-ctx.Done():
		return "", timeoutErr(ctx)
	}
	w := &limitedWriter{ctx: ctx, max: e.opts.MaxOutputBytes}
	done := make(chan error, 1)
	go func() {
		var err error
		defer func() {
			if r := recover(); r != nil {
				err = &TemplateError{Kind: ErrExec, Detail: fmt.Sprintf("panic during execution: %v", r)}
			}
			<-e.sem
			done <- err
		}()
		err = tmpl.Execute(w, data)
	}()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		select {
		case err = <-done:
		default:
			return "", timeoutErr(ctx)
		}
	}
	if err != nil {
		return "", mapExecErr(err)
	}
	return w.buf.String(), nil
}

// bind clones the cached template and binds this execution's helpers.
func (ent *entry) bind(st *execState) (*template.Template, error) {
	c, err := ent.tmpl.Clone()
	if err != nil {
		return nil, &TemplateError{Kind: ErrExec, Detail: "clone failed", Cause: err}
	}
	return c.Option("missingkey=zero").Funcs(st.funcMap()), nil
}

// ------------------------------------------------------------------- API

// Render implements Engine.
func (e *engine) Render(ctx context.Context, r Request) (Result, error) {
	return e.renderSrc(ctx, r.Template, r)
}

// RenderOrFallback implements Engine.
func (e *engine) RenderOrFallback(ctx context.Context, r Request) (Result, error) {
	res, err := e.renderSrc(ctx, r.Template, r)
	if err == nil {
		return res, nil
	}
	if ctx.Err() != nil {
		return Result{}, err // the caller gave up; there is nothing to fall back to
	}
	fres, ferr := e.renderSrc(ctx, fallbackTemplate, r)
	if ferr != nil {
		return Result{}, fmt.Errorf("render fallback failed: %w", ferr)
	}
	fres.Fallback = true
	fres.Warnings = append(fres.Warnings, Warning{Code: "fallback_template", Message: err.Error()})
	return fres, nil
}

func (e *engine) renderSrc(parent context.Context, src string, r Request) (Result, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(parent, e.opts.Timeout)
	defer cancel()
	ent, err := e.compile(src)
	if err != nil {
		return Result{}, err
	}
	now := r.Now
	if now.IsZero() {
		now = e.opts.Now()
	}
	now = now.UTC()
	loc := r.Location
	if loc == nil {
		loc = e.opts.Location
	}
	st := &execState{
		e: e, ctx: ctx, d: dialectFor(r.Dialect, r.Escape), loc: loc, now: now,
		emoji: !e.opts.DisableEmoji, maxSteps: e.opts.MaxSteps,
	}
	tmpl, err := ent.bind(st)
	if err != nil {
		return Result{}, err
	}
	f := &fitter{
		e: e, ctx: ctx, ent: ent, st: st, tmpl: tmpl,
		prep: prepare(r, now, loc), limit: r.MaxLen,
		memo: map[passKey]passResult{},
	}
	res, err := f.fit()
	if err != nil {
		return Result{}, err
	}
	res.Dialect = r.Dialect
	res.Duration = time.Since(start)
	return res, nil
}

// dryRunTimeout bounds Validate's dry-run execution.
const dryRunTimeout = 200 * time.Millisecond

// ValidateWithKnown implements KnownValidator.
func (e *engine) ValidateWithKnown(src string, known KnownKeys) ([]Warning, error) {
	ws, err := e.Validate(src)
	if err != nil {
		return nil, err
	}
	ent, err := e.compile(src)
	if err != nil {
		return nil, err
	}
	return append(ws, keyWarnings(src, ent.uses, known)...), nil
}

// Validate implements Engine.
func (e *engine) Validate(src string) ([]Warning, error) {
	ent, err := e.compile(src)
	if err != nil {
		return nil, err
	}
	warnings := append([]Warning(nil), ent.warnings...)

	ctx, cancel := context.WithTimeout(context.Background(), dryRunTimeout)
	defer cancel()
	now := sampleNow
	st := &execState{
		e: e, ctx: ctx, d: dialectFor(domain.DialectTelegramHTML, nil), loc: e.opts.Location, now: now,
		emoji: !e.opts.DisableEmoji, maxSteps: e.opts.MaxSteps,
	}
	tmpl, err := ent.bind(st)
	if err != nil {
		return nil, err
	}
	for _, g := range sampleGroups() {
		prep := prepare(Request{Group: g, Endpoint: EndpointInfo{ID: "sample", Name: "sample"}}, now, e.opts.Location)
		n := len(prep.alerts)
		for _, v := range []struct {
			k       int
			compact bool
			extra   int
		}{{n, false, 0}, {n, true, 0}, {0, false, 2}, {1, false, 0}} {
			d := prep.pass(v.k, v.compact)
			d.Truncated += v.extra
			d.More += v.extra
			st.steps = st.maxSteps
			if _, err := e.run(ctx, tmpl, d); err != nil {
				return nil, err
			}
		}
	}
	return warnings, nil
}
