package render

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"text/template/parse"
)

const (
	// maxTreeNodes is the most parse-tree nodes a template may have.
	maxTreeNodes = 2000
	// maxRangeNesting is the deepest allowed nesting of range actions.
	maxRangeNesting = 3
)

// TemplateError describes a template problem with its source line. Use
// errors.Is against ErrParse, ErrForbidden or ErrExec to classify it and
// errors.As to read the line.
type TemplateError struct {
	Kind   error  // ErrParse, ErrForbidden or ErrExec
	Line   int    // 1-based source line, 0 if unknown
	Detail string // human-readable cause
	Cause  error  // underlying error, may be nil
}

// Error implements error.
func (e *TemplateError) Error() string {
	s := e.Kind.Error()
	if e.Line > 0 {
		s += " (line " + strconv.Itoa(e.Line) + ")"
	}
	if e.Detail != "" {
		s += ": " + e.Detail
	}
	return s
}

// Unwrap lets errors.Is match the kind and the cause.
func (e *TemplateError) Unwrap() []error {
	if e.Cause == nil {
		return []error{e.Kind}
	}
	return []error{e.Kind, e.Cause}
}

var (
	parseLineRE  = regexp.MustCompile(`template: t:(\d+)`)
	defineRE     = regexp.MustCompile(`\{\{-?\s*(define|block)\b`)
	execPrefixRE = regexp.MustCompile(`^template: t:\d+:\d+: executing "t" at <[^>]*>: `)
)

func lineFromMessage(msg string) int {
	if m := parseLineRE.FindStringSubmatch(msg); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

// lineAt returns the 1-based line of byte offset pos in src.
func lineAt(src string, pos int) int {
	if pos < 0 {
		pos = 0
	}
	if pos > len(src) {
		pos = len(src)
	}
	return strings.Count(src[:pos], "\n") + 1
}

func forbidden(src string, n parse.Node, format string, args ...any) *TemplateError {
	line := 0
	if n != nil {
		line = lineAt(src, int(n.Position()))
	}
	return &TemplateError{Kind: ErrForbidden, Line: line, Detail: fmt.Sprintf(format, args...)}
}

// execError wraps a template execution failure.
func execError(err error) *TemplateError {
	msg := err.Error()
	detail := execPrefixRE.ReplaceAllString(msg, "")
	if hint := fieldHint(detail); hint != "" {
		detail += ". " + hint
	}
	return &TemplateError{
		Kind:   ErrExec,
		Line:   lineFromMessage(msg),
		Detail: detail,
		Cause:  err,
	}
}

// scan is the static checker: it enforces the forbidden constructs and the
// size limits, and collects the facts the linter and the fitter need.
type scan struct {
	src      string
	nodes    int
	refs     map[string]bool // root fields referenced: More, Hidden, Truncated, Compact
	rawLines []int           // lines where raw is applied to a non-literal
	deepLine int             // line of the first range nested at the maximum depth, 0 if none
	err      *TemplateError
}

func (s *scan) fail(n parse.Node, format string, args ...any) {
	if s.err == nil {
		s.err = forbidden(s.src, n, format, args...)
	}
}

func (s *scan) list(l *parse.ListNode, depth int) {
	if l == nil {
		return
	}
	for _, n := range l.Nodes {
		s.node(n, depth)
	}
}

func (s *scan) node(n parse.Node, depth int) {
	if n == nil || s.err != nil {
		return
	}
	s.nodes++
	if s.nodes > maxTreeNodes {
		s.fail(n, "template has more than %d nodes", maxTreeNodes)
		return
	}
	switch n := n.(type) {
	case *parse.ListNode:
		s.list(n, depth)
	case *parse.TextNode, *parse.CommentNode, *parse.BoolNode, *parse.DotNode,
		*parse.NilNode, *parse.NumberNode, *parse.StringNode,
		*parse.BreakNode, *parse.ContinueNode:
	case *parse.ActionNode:
		s.node(n.Pipe, depth)
	case *parse.PipeNode:
		for _, v := range n.Decl {
			s.node(v, depth)
		}
		for _, c := range n.Cmds {
			s.node(c, depth)
		}
	case *parse.CommandNode:
		s.command(n, depth)
	case *parse.IdentifierNode:
		switch n.Ident {
		case "call":
			s.fail(n, "call is not allowed")
		case "_out", "_tick":
			s.fail(n, "identifiers starting with an underscore are reserved")
		}
	case *parse.FieldNode:
		s.ref(n.Ident)
	case *parse.VariableNode:
		if len(n.Ident) > 1 && n.Ident[0] == "$" {
			s.ref(n.Ident[1:])
		}
	case *parse.ChainNode:
		s.node(n.Node, depth)
	case *parse.IfNode:
		s.branch(&n.BranchNode, depth)
	case *parse.WithNode:
		s.branch(&n.BranchNode, depth)
	case *parse.RangeNode:
		if depth+1 > maxRangeNesting {
			s.fail(n, "range is nested more than %d levels deep", maxRangeNesting)
			return
		}
		if depth+1 == maxRangeNesting && s.deepLine == 0 {
			s.deepLine = lineAt(s.src, int(n.Position()))
		}
		s.node(n.Pipe, depth)
		s.list(n.List, depth+1)
		s.list(n.ElseList, depth+1)
	case *parse.TemplateNode:
		s.fail(n, "template, define and block are not allowed")
	default:
		s.fail(n, "unsupported construct %T", n)
	}
}

func (s *scan) branch(b *parse.BranchNode, depth int) {
	s.node(b.Pipe, depth)
	s.list(b.List, depth)
	s.list(b.ElseList, depth)
}

func (s *scan) ref(ident []string) {
	if len(ident) > 0 {
		switch ident[0] {
		case "More", "Hidden", "Truncated", "Compact":
			s.refs[ident[0]] = true
		}
	}
}

func (s *scan) command(c *parse.CommandNode, depth int) {
	if len(c.Args) > 1 {
		if id, ok := c.Args[0].(*parse.IdentifierNode); ok && id.Ident == "raw" {
			if _, lit := c.Args[1].(*parse.StringNode); !lit {
				s.rawLines = append(s.rawLines, lineAt(s.src, int(c.Position())))
			}
		}
	}
	for _, a := range c.Args {
		s.node(a, depth)
	}
}

// helperNodes parses the two snippets the rewrite copies: the _out command
// and the _tick action. The nodes are parsed with the real function map so
// copies behave exactly like hand-written ones.
func helperNodes(funcs template.FuncMap) (*parse.CommandNode, *parse.ActionNode, error) {
	t, err := template.New("h").Funcs(funcs).Parse(`{{ . | _out }}{{ _tick }}`)
	if err != nil {
		return nil, nil, fmt.Errorf("render: parse helper template: %w", err)
	}
	nodes := t.Root.Nodes
	if len(nodes) != 2 {
		return nil, nil, errors.New("render: unexpected helper tree")
	}
	out, ok1 := nodes[0].(*parse.ActionNode)
	tick, ok2 := nodes[1].(*parse.ActionNode)
	if !ok1 || !ok2 || len(out.Pipe.Cmds) != 2 {
		return nil, nil, errors.New("render: unexpected helper nodes")
	}
	return out.Pipe.Cmds[1], tick, nil
}

// rewriter inserts the escaper and the step counter into a parse tree.
type rewriter struct {
	out  *parse.CommandNode
	tick *parse.ActionNode
}

func (rw rewriter) list(l *parse.ListNode) {
	if l == nil {
		return
	}
	for _, n := range l.Nodes {
		switch n := n.(type) {
		case *parse.ActionNode:
			// {{ $x := ... }} produces no output and is left alone.
			if len(n.Pipe.Decl) == 0 {
				n.Pipe.Cmds = append(n.Pipe.Cmds, rw.out.Copy().(*parse.CommandNode))
			}
		case *parse.IfNode:
			rw.branch(&n.BranchNode)
		case *parse.WithNode:
			rw.branch(&n.BranchNode)
		case *parse.RangeNode:
			rw.branch(&n.BranchNode)
		}
	}
}

func (rw rewriter) branch(b *parse.BranchNode) {
	rw.list(b.List)
	rw.list(b.ElseList)
	rw.prependTick(b.List)
	rw.prependTick(b.ElseList)
}

func (rw rewriter) prependTick(l *parse.ListNode) {
	if l == nil {
		return
	}
	l.Nodes = append([]parse.Node{rw.tick.Copy()}, l.Nodes...)
}
