package render

import (
	"context"
	"errors"
	"strconv"
	"text/template"
)

// passKey identifies one memoised render pass.
type passKey struct {
	k       int
	compact bool
}

// passResult is one rendered pass. The footer ("... and N more alerts") is
// kept apart because the engine appends it only when the template does not
// print .More itself.
type passResult struct {
	body   string
	footer string
	vis    int
	// over marks a pass whose raw output exceeded the output cap. During
	// fitting that means "does not fit"; it is an error only when the
	// smallest pass is over.
	over bool
}

// fitter runs the length-fitting algorithm for one Render call.
// Every pass shares the call's deadline.
type fitter struct {
	e     *engine
	ctx   context.Context
	ent   *entry
	st    *execState
	tmpl  *template.Template
	prep  prepared
	limit int // visible budget; <= 0 means unlimited
	memo  map[passKey]passResult
}

func (f *fitter) fits(p passResult) bool {
	return !p.over && (f.limit <= 0 || p.vis <= f.limit)
}

// footer returns the escaped "and N more" footer for a pass showing k alerts,
// or "" when the template prints the number itself or nothing is hidden.
func (f *fitter) footer(k int, body string) string {
	if f.ent.refsMore {
		return ""
	}
	more := len(f.prep.alerts) - k + f.prep.base.Truncated
	if more <= 0 {
		return ""
	}
	word := "alerts"
	if more == 1 {
		word = "alert"
	}
	msg := f.st.d.Escape("… and " + strconv.Itoa(more) + " more " + word)
	if body == "" {
		return msg
	}
	return "\n\n" + msg
}

// render executes one pass showing the first k alerts.
func (f *fitter) render(k int, compact bool) (passResult, error) {
	key := passKey{k, compact}
	if p, ok := f.memo[key]; ok {
		return p, nil
	}
	f.st.steps = f.st.maxSteps
	body, err := f.e.run(f.ctx, f.tmpl, f.prep.pass(k, compact))
	if errors.Is(err, ErrOutputTooLarge) {
		p := passResult{over: true}
		f.memo[key] = p
		return p, nil
	}
	if err != nil {
		return passResult{}, err
	}
	p := passResult{body: body, footer: f.footer(k, body)}
	p.vis = f.st.d.VisibleLen(p.body + p.footer)
	f.memo[key] = p
	return p, nil
}

// largestFit returns the largest k in [lo, hi] whose pass fits, or -1.
func (f *fitter) largestFit(lo, hi int, compact bool) (int, passResult, error) {
	best, bestPass := -1, passResult{}
	for lo <= hi {
		mid := (lo + hi) / 2
		p, err := f.render(mid, compact)
		if err != nil {
			return 0, passResult{}, err
		}
		if f.fits(p) {
			best, bestPass = mid, p
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return best, bestPass, nil
}

func (f *fitter) result(k int, p passResult) Result {
	n := len(f.prep.alerts)
	res := Result{
		Text:       p.body + p.footer,
		VisibleLen: p.vis,
		Shown:      k,
		Hidden:     n - k,
	}
	if res.Hidden > 0 {
		res.Warnings = append(res.Warnings, Warning{Code: "summarized",
			Message: strconv.Itoa(res.Hidden) + " alert(s) omitted to fit the message length"})
	}
	return res
}

// fit implements the algorithm.
func (f *fitter) fit() (Result, error) {
	n := len(f.prep.alerts)
	k0 := min(n, maxExposedAlerts)

	// 1. Pass A with everything the template may see.
	p, err := f.render(k0, false)
	if err != nil {
		return Result{}, err
	}
	if f.fits(p) {
		return f.result(k0, p), nil
	}

	// 2-3. Largest k for pass A.
	kA, pA, err := f.largestFit(0, k0-1, false)
	if err != nil {
		return Result{}, err
	}
	if kA >= min(n, 3) {
		return f.result(kA, pA), nil
	}

	// 4. Pass B (compact) when the template reacts to .Compact.
	minShow := min(n, 1)
	kB, pB := -1, passResult{}
	if f.ent.refsCompact {
		if p, err = f.render(k0, true); err != nil {
			return Result{}, err
		}
		if f.fits(p) {
			kB, pB = k0, p
		} else if kB, pB, err = f.largestFit(0, k0-1, true); err != nil {
			return Result{}, err
		}
	}
	switch {
	case kB >= minShow && kB > kA:
		return f.result(kB, pB), nil
	case kA >= minShow:
		return f.result(kA, pA), nil
	}

	// 5. Even one compact alert does not fit: hard-truncate it.
	return f.hardTruncate(minShow)
}

func (f *fitter) hardTruncate(k int) (Result, error) {
	p, err := f.render(k, true)
	if err != nil {
		return Result{}, err
	}
	if p.over {
		return Result{}, ErrOutputTooLarge
	}
	d := f.st.d
	footer := p.footer
	budget := f.limit - d.VisibleLen(footer)
	if budget < 1 {
		footer, budget = "", f.limit
	}
	text := d.Truncate(p.body, budget, "…") + footer
	if d.VisibleLen(text) > f.limit { // defensive: markers pairing across the seam
		text = d.Truncate(text, f.limit, "…")
	}
	res := f.result(k, passResult{body: text, vis: d.VisibleLen(text)})
	res.Truncated = true
	res.Warnings = append(res.Warnings, Warning{Code: "truncated",
		Message: "message was hard-truncated to fit the length limit"})
	return res, nil
}
