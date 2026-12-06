package render

import (
	"maps"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"text/template/parse"
	"unicode"
)

// KnownKeys lists the map keys an endpoint is known to carry. ValidateWithKnown
// compares the label, annotation and tag names a template reads against it.
type KnownKeys struct {
	Labels      []string
	Annotations []string
	Tags        []string
	// Observed is true when the lists come from alerts that were really
	// received. When false nothing is known about label and annotation names,
	// so they are not checked.
	Observed bool
}

// Codes of the key warnings. They are warnings, never errors: an alert may
// legitimately leave a key out, and a missing key renders as nothing.
const (
	CodeUnknownLabel      = "unknown_label"
	CodeUnknownAnnotation = "unknown_annotation"
	CodeUnknownTag        = "unknown_tag"
	// CodeKeysUnchecked is a neutral note, not a problem: no alerts have been
	// received yet, so label and annotation names cannot be checked.
	CodeKeysUnchecked = "keys_unchecked"
)

// kind is what the static analysis knows about the value of an expression.
type kind uint8

const (
	kUnknown kind = iota
	kData
	kAlert
	kAlerts
	kLabels
	kAnnotations
	kTags
)

// keyUse is one place where a template reads a key of a label, annotation or
// tag map: .Labels.severity, index .Annotations "summary", label .Labels "x".
type keyUse struct {
	kind kind
	key  string
	pos  int // byte offset of the key text in the source
}

// analyzer walks a parsed template and collects the keys it reads. It is a
// best-effort analysis: it follows dot through with and range over .Alerts,
// .Firing and .Resolved, and variables declared with := or range, but not
// values that pass through helper functions or are computed.
type analyzer struct {
	src  string
	uses []keyUse
}

type varScope map[string]kind

func (v varScope) clone() varScope {
	c := make(varScope, len(v)+2)
	maps.Copy(c, v)
	return c
}

// analyze returns the key reads of the tree rooted at root, in source order.
func analyze(src string, root *parse.ListNode) []keyUse {
	a := &analyzer{src: src}
	vars := varScope{"$": kData}
	a.list(root, kData, vars)
	sort.SliceStable(a.uses, func(i, j int) bool { return a.uses[i].pos < a.uses[j].pos })
	return a.uses
}

func (a *analyzer) list(l *parse.ListNode, dot kind, vars varScope) {
	if l == nil {
		return
	}
	for _, n := range l.Nodes {
		a.node(n, dot, vars)
	}
}

func (a *analyzer) node(n parse.Node, dot kind, vars varScope) {
	switch n := n.(type) {
	case *parse.ActionNode:
		k := a.pipe(n.Pipe, dot, vars)
		for _, d := range n.Pipe.Decl {
			vars[d.Ident[0]] = k
		}
	case *parse.IfNode:
		inner := vars.clone()
		a.pipe(n.Pipe, dot, inner)
		a.list(n.List, dot, inner)
		a.list(n.ElseList, dot, vars.clone())
	case *parse.WithNode:
		inner := vars.clone()
		k := a.pipe(n.Pipe, dot, inner)
		for _, d := range n.Pipe.Decl {
			inner[d.Ident[0]] = k
		}
		a.list(n.List, k, inner)
		a.list(n.ElseList, dot, vars.clone())
	case *parse.RangeNode:
		inner := vars.clone()
		k := a.pipe(n.Pipe, dot, inner)
		elem := kUnknown
		if k == kAlerts {
			elem = kAlert
		}
		switch len(n.Pipe.Decl) {
		case 1:
			inner[n.Pipe.Decl[0].Ident[0]] = elem
		case 2:
			inner[n.Pipe.Decl[0].Ident[0]] = kUnknown
			inner[n.Pipe.Decl[1].Ident[0]] = elem
		}
		a.list(n.List, elem, inner)
		a.list(n.ElseList, dot, vars.clone())
	case *parse.ListNode:
		a.list(n, dot, vars)
	}
}

// pipe evaluates a pipeline and returns the kind of its first command (later
// stages receive the earlier value as their last argument, which is never a
// map that is indexed).
func (a *analyzer) pipe(p *parse.PipeNode, dot kind, vars varScope) kind {
	if p == nil {
		return kUnknown
	}
	k := kUnknown
	for i, c := range p.Cmds {
		ck := a.command(c, dot, vars)
		if i == 0 {
			k = ck
		} else {
			k = kUnknown
		}
	}
	return k
}

func (a *analyzer) command(c *parse.CommandNode, dot kind, vars varScope) kind {
	if len(c.Args) == 0 {
		return kUnknown
	}
	if id, ok := c.Args[0].(*parse.IdentifierNode); ok {
		return a.call(id.Ident, c.Args[1:], dot, vars)
	}
	k := a.operand(c.Args[0], dot, vars)
	for _, x := range c.Args[1:] {
		a.operand(x, dot, vars)
	}
	return k
}

// call handles a function call: index and the label helpers read keys, any
// other function only has its arguments scanned.
func (a *analyzer) call(name string, args []parse.Node, dot kind, vars varScope) kind {
	kinds := make([]kind, len(args))
	for i, x := range args {
		kinds[i] = a.operand(x, dot, vars)
	}
	if len(args) == 0 {
		return kUnknown
	}
	switch name {
	case "index":
		m := kinds[0]
		for _, x := range args[1:] {
			if isMapKind(m) {
				if s, ok := x.(*parse.StringNode); ok {
					a.uses = append(a.uses, keyUse{kind: m, key: s.Text, pos: int(s.Position()) + 1})
				}
				m = kUnknown
			}
		}
		if kinds[0] == kAlerts && len(args) == 2 {
			if _, ok := args[1].(*parse.NumberNode); ok {
				return kAlert
			}
		}
	case "label", "labelOr", "hasLabel":
		if len(args) >= 2 && isMapKind(kinds[0]) {
			if s, ok := args[1].(*parse.StringNode); ok {
				a.uses = append(a.uses, keyUse{kind: kinds[0], key: s.Text, pos: int(s.Position()) + 1})
			}
		}
	case "pick":
		if isMapKind(kinds[0]) {
			for _, x := range args[1:] {
				if s, ok := x.(*parse.StringNode); ok {
					a.uses = append(a.uses, keyUse{kind: kinds[0], key: s.Text, pos: int(s.Position()) + 1})
				}
			}
		}
	}
	return kUnknown
}

func isMapKind(k kind) bool { return k == kLabels || k == kAnnotations || k == kTags }

func (a *analyzer) operand(n parse.Node, dot kind, vars varScope) kind {
	switch n := n.(type) {
	case *parse.DotNode:
		return dot
	case *parse.FieldNode:
		return a.chain(dot, n.Ident, n)
	case *parse.VariableNode:
		base, ok := vars[n.Ident[0]]
		if !ok {
			base = kUnknown
		}
		return a.chain(base, n.Ident[1:], n)
	case *parse.ChainNode:
		return a.chain(a.operand(n.Node, dot, vars), n.Field, n)
	case *parse.PipeNode:
		return a.pipe(n, dot, vars)
	}
	return kUnknown
}

// chain follows a field chain from a base value and records the map keys it
// reads.
func (a *analyzer) chain(base kind, idents []string, n parse.Node) kind {
	k := base
	for _, id := range idents {
		switch {
		case isMapKind(k):
			a.uses = append(a.uses, keyUse{kind: k, key: id, pos: a.fieldPos(n, id)})
			k = kUnknown
		case k == kData:
			k = dataField(id)
		case k == kAlert:
			k = alertField(id)
		default:
			k = kUnknown
		}
	}
	return k
}

func dataField(name string) kind {
	switch name {
	case "GroupLabels", "CommonLabels", "RouteLabels":
		return kLabels
	case "CommonAnnotations":
		return kAnnotations
	case "Tags":
		return kTags
	case "Alerts", "Firing", "Resolved":
		return kAlerts
	}
	return kUnknown
}

func alertField(name string) kind {
	switch name {
	case "Labels":
		return kLabels
	case "Annotations":
		return kAnnotations
	}
	return kUnknown
}

// fieldPos finds the byte offset of ".key" after the node position.
func (a *analyzer) fieldPos(n parse.Node, key string) int {
	p := int(n.Position())
	if p < 0 || p > len(a.src) {
		return 0
	}
	end := min(p+256, len(a.src))
	if i := strings.Index(a.src[p:end], "."+key); i >= 0 {
		return p + i + 1
	}
	return p
}

// ------------------------------------------------------------ warnings

// keyWarnings turns the key reads of a template into warnings against the
// known keys. Each (kind, key) pair is reported once, at its first use.
func keyWarnings(src string, uses []keyUse, known KnownKeys) []Warning {
	if len(uses) == 0 {
		return nil
	}
	sets := map[kind]map[string]bool{
		kLabels:      toSet(known.Labels),
		kAnnotations: toSet(known.Annotations),
		kTags:        toSet(known.Tags),
	}
	lists := map[kind][]string{kLabels: known.Labels, kAnnotations: known.Annotations, kTags: known.Tags}
	var out []Warning
	seen := map[string]bool{}
	unchecked := false
	for _, u := range uses {
		if (u.kind == kLabels || u.kind == kAnnotations) && !known.Observed {
			unchecked = true
			continue
		}
		if u.kind == kTags && !known.Observed && len(known.Tags) == 0 {
			continue
		}
		if sets[u.kind][u.key] {
			continue
		}
		id := strconv.Itoa(int(u.kind)) + "\x00" + u.key
		if seen[id] {
			continue
		}
		seen[id] = true
		line, col := lineCol(src, u.pos)
		w := Warning{Line: line, Column: col, Key: u.key, Suggest: closest(u.key, lists[u.kind])}
		w.Code, w.Message = keyMessage(u.kind, u.key, w.Suggest)
		out = append(out, w)
	}
	if unchecked {
		out = append(out, Warning{Code: CodeKeysUnchecked,
			Message: "We have not received alerts on this endpoint yet, so label names cannot be checked."})
	}
	return out
}

func keyMessage(k kind, key, suggest string) (code, msg string) {
	hint := ""
	if suggest != "" {
		hint = " Did you mean \"" + suggest + "\"?"
	}
	switch k {
	case kAnnotations:
		return CodeUnknownAnnotation, "The annotation \"" + key + "\" has not appeared in any alert received by this endpoint." + hint + " If it is missing, nothing is shown."
	case kTags:
		return CodeUnknownTag, "The tag \"" + key + "\" is not set on this endpoint and was not sent with any recent alert." + hint + " If it is missing, nothing is shown."
	}
	return CodeUnknownLabel, "The label \"" + key + "\" has not appeared in any alert received by this endpoint." + hint + " If it is missing, nothing is shown."
}

func toSet(l []string) map[string]bool {
	m := make(map[string]bool, len(l))
	for _, s := range l {
		m[s] = true
	}
	return m
}

// lineCol returns the 1-based line and column (in characters) of byte offset
// pos in src.
func lineCol(src string, pos int) (line, col int) {
	if pos < 0 {
		pos = 0
	}
	if pos > len(src) {
		pos = len(src)
	}
	line = strings.Count(src[:pos], "\n") + 1
	start := strings.LastIndexByte(src[:pos], '\n') + 1
	col = len([]rune(src[start:pos])) + 1
	return line, col
}

// -------------------------------------------------------- did you mean

// closest returns the candidate most like word, or "" when none is close.
func closest(word string, candidates []string) string {
	nw := normalizeKey(word)
	if nw == "" {
		return ""
	}
	best, bestD := "", 1<<30
	for _, c := range candidates {
		if c == word {
			return ""
		}
		nc := normalizeKey(c)
		d := editDistance(nw, nc)
		if nc != "" && nw != nc && (strings.HasPrefix(nc, nw) || strings.HasPrefix(nw, nc)) && min(len(nw), len(nc)) >= 3 {
			d = min(d, 1)
		}
		if d < bestD || (d == bestD && c < best) {
			best, bestD = c, d
		}
	}
	limit := 1
	switch {
	case len(nw) > 8:
		limit = 3
	case len(nw) > 4:
		limit = 2
	}
	if bestD > limit {
		return ""
	}
	return best
}

// normalizeKey lowercases a key and drops separators, so "alert_name" and
// "alertName" are close to "alertname".
func normalizeKey(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '_' || r == '-' || r == '.' {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// editDistance is the Levenshtein distance between a and b (in runes).
func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}

// ------------------------------------------------ unknown struct fields

var fieldErrRE = regexp.MustCompile(`can't evaluate field (\w+) in type (?:\*?render\.)?(\w+)`)

// structTypes are the structs templates can reach.
var structTypes = map[string]reflect.Type{
	"Data":         reflect.TypeFor[Data](),
	"AlertData":    reflect.TypeFor[AlertData](),
	"Counts":       reflect.TypeFor[Counts](),
	"EndpointData": reflect.TypeFor[EndpointData](),
}

// fieldHint returns "Did you mean .Title?" for an execution error about an
// unknown struct field, or "" when no field is close.
func fieldHint(msg string) string {
	m := fieldErrRE.FindStringSubmatch(msg)
	if m == nil {
		return ""
	}
	t, ok := structTypes[m[2]]
	if !ok {
		return ""
	}
	names := make([]string, 0, t.NumField())
	for f := range t.Fields() {
		if f.IsExported() {
			names = append(names, f.Name)
		}
	}
	if s := closest(m[1], names); s != "" {
		return "Did you mean ." + s + "?"
	}
	return ""
}
