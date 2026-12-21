package cmd

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A line beside a table is anything a command writes to stdout itself, next
// to a table it draws through cmd.Output: a caption above it, a total, a
// heading, a block after it. The Formatter judges every table against
// --fields, but it cannot see those lines. They must follow the selection on
// their own: a list that matches nothing is refused with exit 4 and must
// leave stdout empty, and a line that describes a table must not survive the
// table it describes.
//
// The scan below reads every non-test Go file under cmd/ and judges each
// function that draws a table. In such a function, every write to stdout must
// be accepted in one of three ways. A write is a fmt.Fprint, Fprintf or
// Fprintln to stdout, a call that hands stdout to a same-package helper that
// writes to it, or a call to a local closure that writes to stdout:
//
//   - a gate: the write sits in the body of an if whose condition holds a
//     SelectsAny or SelectSections result among its && conjuncts;
//   - a guard return: an earlier statement of an enclosing block is an if
//     whose condition is only negated such results, and whose body returns;
//   - a sentence-only path: the write sits in the body of an if that returns
//     and draws no table, and no table has been judged earlier in the
//     function, so on that path the sentence is the whole output.
//
// Anything else is a finding, unless proseGateAllow names the function with a
// count and a reason. Uses are matched in line order, so the first count pass
// and every further one is a finding.
//
// What the scan sees: each function is judged on its own. A stdout write made
// through a same-package, receiver-less helper that draws no table is judged
// at the call that hands the helper stdout as an io.Writer argument; helpers
// that pass the writer on to another such helper are followed to a fixed
// point. A helper that draws a table is judged on its own instead, so handing
// it stdout is not a write in its caller. A stdout write made in a local
// closure is judged at each call of the identifier the closure is bound to
// (by :=, = or var), and a literal invoked in place is judged at that call.
//
// Limits: the scan does not see a guard on a different table than the one the
// line describes (any negated selection guard is accepted), a writer held in
// a struct field or passed as anything but an io.Writer parameter, a method
// that writes for the table its caller draws, a closure passed as a value to
// another function, or a helper in another package. An empty-state branch is trusted to be the whole
// output on its path. So the scan does not find every ungated write:
// TestFieldsTreeWalk's table-unknown subtest and
// TestFieldsProseFollowsTheSelection check the same contract at run time and
// are the backstop.

// proseFinding is one stdout write beside a table that no gate covers.
type proseFinding struct {
	Path string // repository-relative, slash-separated
	Line int
	Func string
}

func (f proseFinding) String() string {
	return fmt.Sprintf("%s:%d: in %s", f.Path, f.Line, f.Func)
}

// proseAllowance lets one function make count ungated stdout writes.
type proseAllowance struct {
	count  int
	reason string // why the line never sits beside a refused or withheld table
}

// proseGateAllow maps a repository-relative path to the functions in it that
// may write ungated lines, each with how many and why.
var proseGateAllow = map[string]map[string]proseAllowance{
	"cmd/jobs/delete.go": {
		"reportBulkDelete": {count: 1, reason: "the success line jobs delete prints after the jobs were deleted; " +
			"once a change is sent an unmatched list never refuses, so the line never sits beside a refusal"},
	},
	"cmd/jobs/economics_render.go": {
		"renderSection": {count: 1, reason: "the section heading; its only caller judges the four sections in one " +
			"SelectSections call and calls it only for a drawn section"},
	},
}

// proseScanStats says what the scan saw, so a broken parser or matcher cannot
// pass by seeing nothing.
type proseScanStats struct {
	Scanned      []string // every parsed file, repository-relative
	Writes       int      // stdout writes in functions that draw a table
	Gated        int      // accepted by a gate or a guard return
	SentenceOnly int      // accepted as a sentence-only path
}

func (s *proseScanStats) add(o proseScanStats) {
	s.Scanned = append(s.Scanned, o.Scanned...)
	s.Writes += o.Writes
	s.Gated += o.Gated
	s.SentenceOnly += o.SentenceOnly
}

// scanUngatedProse judges every package directory under root/cmd and returns
// the findings left after proseGateAllow, sorted by path and line.
func scanUngatedProse(root string) ([]proseFinding, proseScanStats, error) {
	var stats proseScanStats
	dirSet := map[string]bool{}
	err := filepath.WalkDir(filepath.Join(root, "cmd"), func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			dirSet[filepath.Dir(path)] = true
		}
		return nil
	})
	if err != nil {
		return nil, stats, err
	}
	dirs := make([]string, 0, len(dirSet))
	for dir := range dirSet {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)

	var findings []proseFinding
	for _, dir := range dirs {
		raw, st, err := packageUngatedProse(root, dir)
		if err != nil {
			return nil, stats, err
		}
		stats.add(st)
		findings = append(findings, applyProseAllowances(raw, proseGateAllow)...)
	}
	sort.SliceStable(findings, func(i, j int) bool {
		if findings[i].Path != findings[j].Path {
			return findings[i].Path < findings[j].Path
		}
		return findings[i].Line < findings[j].Line
	})
	sort.Strings(stats.Scanned)
	return findings, stats, nil
}

// applyProseAllowances drops the allowed writes from raw findings, matching
// each function's uses in line order.
func applyProseAllowances(raw []proseFinding, allow map[string]map[string]proseAllowance) []proseFinding {
	sorted := append([]proseFinding(nil), raw...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Path != sorted[j].Path {
			return sorted[i].Path < sorted[j].Path
		}
		return sorted[i].Line < sorted[j].Line
	})
	used := map[string]int{}
	var kept []proseFinding
	for _, f := range sorted {
		key := f.Path + "\x00" + f.Func
		if a, ok := allow[f.Path][f.Func]; ok && used[key] < a.count {
			used[key]++
			continue
		}
		kept = append(kept, f)
	}
	return kept
}

// proseAllowanceMismatches checks each allowance against the function it
// names and reports every one that has no reason or whose count differs from
// the function's real number of ungated writes. A count above the real one is
// stale: it would let a later ungated write in that function through.
func proseAllowanceMismatches(root string, allow map[string]map[string]proseAllowance) ([]string, error) {
	paths := make([]string, 0, len(allow))
	for path := range allow {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	var problems []string
	for _, path := range paths {
		dir := filepath.Dir(filepath.Join(root, filepath.FromSlash(path)))
		raw, _, err := packageUngatedProse(root, dir)
		if err != nil {
			return nil, fmt.Errorf("allowlisted file %s: %w", path, err)
		}
		actual := map[string]int{}
		for _, f := range raw {
			if f.Path == path {
				actual[f.Func]++
			}
		}
		funcs := make([]string, 0, len(allow[path]))
		for fn := range allow[path] {
			funcs = append(funcs, fn)
		}
		sort.Strings(funcs)
		for _, fn := range funcs {
			a := allow[path][fn]
			if a.reason == "" {
				problems = append(problems, fmt.Sprintf("allowlist entry %s %s has no reason", path, fn))
			}
			if a.count != actual[fn] {
				problems = append(problems, fmt.Sprintf("allowlist entry %s %s allows %d ungated writes but the function has %d",
					path, fn, a.count, actual[fn]))
			}
		}
	}
	return problems, nil
}

// proseFile is one parsed file with the local names the matchers need.
type proseFile struct {
	rel     string
	fset    *token.FileSet
	file    *ast.File
	fmtName string // local name of "fmt", "" when not imported
	ioName  string // local name of "io", "" when not imported
	inCmd   bool   // package cmd itself, where the Formatter is a bare Output
}

// proseUnit is one function body judged on its own: a FuncDecl, or a FuncLit
// (which its enclosing body does not descend into).
type proseUnit struct {
	pf      *proseFile
	name    string
	params  *ast.FieldList
	decl    *ast.FuncDecl // set for a package-level, receiver-less FuncDecl
	calls   []proseCall
	assigns []*ast.AssignStmt
	values  []*ast.ValueSpec // local var specs
}

// proseCall is a call in a unit with the nodes enclosing it, outermost first.
type proseCall struct {
	call  *ast.CallExpr
	stack []ast.Node
}

var (
	judgedMethods = map[string]bool{"Render": true, "RenderTable": true, "RenderJSON": true, "SelectsAny": true, "SelectSections": true}
	gateMethods   = map[string]bool{"SelectsAny": true, "SelectSections": true}
	fprintFuncs   = map[string]bool{"Fprint": true, "Fprintf": true, "Fprintln": true}
)

// packageUngatedProse parses the non-test Go files of one package directory
// and returns every ungated stdout write in it, before allowances.
func packageUngatedProse(root, dir string) ([]proseFinding, proseScanStats, error) {
	var stats proseScanStats
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, stats, err
	}
	fset := token.NewFileSet()
	var units []*proseUnit
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(dir, name)
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil, stats, err
		}
		rel = filepath.ToSlash(rel)
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, stats, err
		}
		pf := &proseFile{rel: rel, fset: fset, file: file, inCmd: file.Name.Name == "cmd"}
		for _, imp := range file.Imports {
			importPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return nil, stats, fmt.Errorf("%s: bad import path %s: %w", rel, imp.Path.Value, err)
			}
			if importPath != "fmt" && importPath != "io" {
				continue
			}
			local := importPath
			if imp.Name != nil {
				local = imp.Name.Name
			}
			if local == "_" || local == "." {
				continue
			}
			if importPath == "fmt" {
				pf.fmtName = local
			} else {
				pf.ioName = local
			}
		}
		stats.Scanned = append(stats.Scanned, rel)
		units = append(units, fileUnits(pf)...)
	}

	// The package's functions that draw or judge a table, directly or through
	// another of them, to a fixed point.
	renders := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for _, u := range units {
			if u.decl == nil || renders[u.decl.Name.Name] {
				continue
			}
			for _, c := range u.calls {
				if isJudgedCall(u.pf, c.call, renders) {
					renders[u.decl.Name.Name] = true
					changed = true
					break
				}
			}
		}
	}

	// The package's receiver-less functions that draw no table but write to
	// an io.Writer parameter, directly or through another of them, each with
	// the parameter positions it writes to, to a fixed point. A function in
	// renders is judged on its own, so passing it stdout is not a write.
	writerHelpers := map[string]map[int]bool{}
	for changed := true; changed; {
		changed = false
		for _, u := range units {
			if u.decl == nil || renders[u.decl.Name.Name] {
				continue
			}
			name := u.decl.Name.Name
			for _, p := range u.writerParams() {
				if writerHelpers[name][p.pos] || !u.writesTo(p.name, writerHelpers) {
					continue
				}
				if writerHelpers[name] == nil {
					writerHelpers[name] = map[int]bool{}
				}
				writerHelpers[name][p.pos] = true
				changed = true
			}
		}
	}

	var findings []proseFinding
	for _, u := range units {
		found, st := u.judge(renders, writerHelpers)
		findings = append(findings, found...)
		stats.Writes += st.Writes
		stats.Gated += st.Gated
		stats.SentenceOnly += st.SentenceOnly
	}
	return findings, stats, nil
}

// fileUnits splits a file into units: each FuncDecl body, and each FuncLit
// body anywhere, named after the declaration that holds it.
func fileUnits(pf *proseFile) []*proseUnit {
	var units []*proseUnit
	for _, decl := range pf.file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body == nil {
				continue
			}
			u := collectUnit(pf, d.Name.Name, d.Type.Params, d.Body, &units)
			if d.Recv == nil {
				u.decl = d
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok || len(vs.Names) == 0 {
					continue
				}
				owner := vs.Names[0].Name
				for _, v := range vs.Values {
					ast.Inspect(v, func(n ast.Node) bool {
						if lit, ok := n.(*ast.FuncLit); ok {
							collectUnit(pf, owner+" (function literal)", lit.Type.Params, lit.Body, &units)
							return false
						}
						return true
					})
				}
			}
		}
	}
	return units
}

// collectUnit records body as one unit and every FuncLit inside it as its own.
func collectUnit(pf *proseFile, name string, params *ast.FieldList, body *ast.BlockStmt, units *[]*proseUnit) *proseUnit {
	u := &proseUnit{pf: pf, name: name, params: params}
	*units = append(*units, u)
	litName := strings.TrimSuffix(name, " (function literal)") + " (function literal)"
	var stack []ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		switch x := n.(type) {
		case *ast.FuncLit:
			collectUnit(pf, litName, x.Type.Params, x.Body, units)
			return false
		case *ast.CallExpr:
			u.calls = append(u.calls, proseCall{call: x, stack: append([]ast.Node(nil), stack...)})
		case *ast.AssignStmt:
			u.assigns = append(u.assigns, x)
		case *ast.ValueSpec:
			u.values = append(u.values, x)
		}
		stack = append(stack, n)
		return true
	})
	return u
}

// proseParam is a named io.Writer parameter and its position in the list.
type proseParam struct {
	pos  int
	name string
}

// writerParams returns the unit's named io.Writer parameters. Each name in a
// field takes one position, and an unnamed field takes one.
func (u *proseUnit) writerParams() []proseParam {
	var out []proseParam
	if u.params == nil {
		return out
	}
	pos := 0
	for _, field := range u.params.List {
		if len(field.Names) == 0 {
			pos++
			continue
		}
		for _, n := range field.Names {
			if isIOWriter(u.pf, field.Type) && n.Name != "_" {
				out = append(out, proseParam{pos: pos, name: n.Name})
			}
			pos++
		}
	}
	return out
}

// isIOWriter reports the type io.Writer under the file's name for "io".
func isIOWriter(pf *proseFile, e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Writer" || pf.ioName == "" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == pf.ioName
}

// writesTo reports a call in the unit that writes through the identifier name.
func (u *proseUnit) writesTo(name string, writers map[string]map[int]bool) bool {
	isName := func(e ast.Expr) bool {
		id, ok := ast.Unparen(e).(*ast.Ident)
		return ok && id.Name == name
	}
	closures := u.closuresWriting(isName, writers)
	for _, c := range u.calls {
		if u.writesThrough(c.call, isName, writers, closures) {
			return true
		}
	}
	return false
}

// writesThrough reports a call that writes through a writer target accepts: a
// Fprint, Fprintf or Fprintln whose first argument it accepts, a call to a
// writer helper with such an argument at a position the helper writes to, a
// call to a closure in closures, or a function literal invoked in place whose
// body makes such a call.
func (u *proseUnit) writesThrough(call *ast.CallExpr, target func(ast.Expr) bool, writers map[string]map[int]bool, closures map[string]bool) bool {
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		if !fprintFuncs[fun.Sel.Name] || u.pf.fmtName == "" || len(call.Args) == 0 {
			return false
		}
		if pkg, ok := fun.X.(*ast.Ident); !ok || pkg.Name != u.pf.fmtName {
			return false
		}
		return target(call.Args[0])
	case *ast.Ident:
		if closures[fun.Name] {
			return true
		}
		for pos := range writers[fun.Name] {
			if pos < len(call.Args) && target(call.Args[pos]) {
				return true
			}
		}
	case *ast.FuncLit:
		return u.litWrites(fun, target, writers, closures)
	}
	return false
}

// litWrites reports a call in the literal's body that writes through a writer
// target accepts. A literal nested in it counts only when invoked in place:
// one passed as a value may never run.
func (u *proseUnit) litWrites(lit *ast.FuncLit, target func(ast.Expr) bool, writers map[string]map[int]bool, closures map[string]bool) bool {
	found := false
	ast.Inspect(lit.Body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if u.writesThrough(x, target, writers, closures) {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

// closureWriters returns the identifiers the unit binds to a function literal
// that writes to stdout: through a stdout source, an identifier in stdout, a
// writer helper given either, or another such closure.
func (u *proseUnit) closureWriters(stdout map[string]bool, writers map[string]map[int]bool) map[string]bool {
	return u.closuresWriting(u.isStdout(stdout), writers)
}

// closuresWriting returns the identifiers the unit binds to a function literal,
// by :=, = or a local var spec, whose body writes through a writer target
// accepts, directly or through another of them, to a fixed point.
func (u *proseUnit) closuresWriting(target func(ast.Expr) bool, writers map[string]map[int]bool) map[string]bool {
	bound := map[string][]*ast.FuncLit{}
	bind := func(lhs, rhs ast.Expr) {
		id, ok := lhs.(*ast.Ident)
		if !ok {
			return
		}
		if lit, ok := ast.Unparen(rhs).(*ast.FuncLit); ok {
			bound[id.Name] = append(bound[id.Name], lit)
		}
	}
	for _, a := range u.assigns {
		if (a.Tok != token.DEFINE && a.Tok != token.ASSIGN) || len(a.Lhs) != len(a.Rhs) {
			continue
		}
		for i := range a.Lhs {
			bind(a.Lhs[i], a.Rhs[i])
		}
	}
	for _, vs := range u.values {
		if len(vs.Names) != len(vs.Values) {
			continue
		}
		for i := range vs.Names {
			bind(vs.Names[i], vs.Values[i])
		}
	}

	closures := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for name, lits := range bound {
			if closures[name] {
				continue
			}
			for _, lit := range lits {
				if u.litWrites(lit, target, writers, closures) {
					closures[name] = true
					changed = true
					break
				}
			}
		}
	}
	return closures
}

// judge classifies every stdout write of a unit that draws a table.
func (u *proseUnit) judge(renders map[string]bool, writers map[string]map[int]bool) ([]proseFinding, proseScanStats) {
	var stats proseScanStats
	var tableCalls []*ast.CallExpr
	for _, c := range u.calls {
		if isJudgedCall(u.pf, c.call, renders) && !inJSONBranch(u.pf, c.stack) {
			tableCalls = append(tableCalls, c.call)
		}
	}
	if len(tableCalls) == 0 {
		return nil, stats
	}

	stdout, gates := map[string]bool{}, map[string]bool{}
	for _, a := range u.assigns {
		if (a.Tok != token.DEFINE && a.Tok != token.ASSIGN) || len(a.Lhs) != len(a.Rhs) {
			continue
		}
		for i, lhs := range a.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok {
				continue
			}
			if isStdoutSource(u.pf, a.Rhs[i]) {
				stdout[id.Name] = true
			}
			if isGateCall(u.pf, a.Rhs[i]) {
				gates[id.Name] = true
			}
		}
	}
	for _, p := range u.writerParams() {
		stdout[p.name] = true
	}
	closures := u.closureWriters(stdout, writers)

	var findings []proseFinding
	for _, c := range u.calls {
		if !u.isStdoutWrite(c.call, stdout, writers, closures) {
			continue
		}
		stats.Writes++
		switch {
		case gatedByCondition(u.pf, c.stack, gates) || gatedByGuard(u.pf, c.stack, gates):
			stats.Gated++
		case sentenceOnly(u.pf, c, tableCalls):
			stats.SentenceOnly++
		default:
			findings = append(findings, proseFinding{
				Path: u.pf.rel,
				Line: u.pf.fset.Position(c.call.Pos()).Line,
				Func: u.name,
			})
		}
	}
	return findings, stats
}

// isStdoutWrite reports a Fprint, Fprintf or Fprintln whose writer is stdout,
// a call to a writer helper given stdout at a position it writes to, a call to
// a closure that writes to stdout, or a literal invoked in place that does.
func (u *proseUnit) isStdoutWrite(call *ast.CallExpr, stdout map[string]bool, writers map[string]map[int]bool, closures map[string]bool) bool {
	return u.writesThrough(call, u.isStdout(stdout), writers, closures)
}

// isStdout returns a test for a stdout writer: an identifier in stdout, or a
// stdout source.
func (u *proseUnit) isStdout(stdout map[string]bool) func(ast.Expr) bool {
	return func(e ast.Expr) bool {
		e = ast.Unparen(e)
		if id, ok := e.(*ast.Ident); ok {
			return stdout[id.Name]
		}
		return isStdoutSource(u.pf, e)
	}
}

// isStdoutSource reports x.OutOrStdout() or <Output>.Writer().
func isStdoutSource(pf *proseFile, e ast.Expr) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	return sel.Sel.Name == "OutOrStdout" || (sel.Sel.Name == "Writer" && isOutputRecv(pf, sel.X))
}

// isOutputRecv reports the Formatter: Output inside package cmd, or <ident>.Output.
func isOutputRecv(pf *proseFile, e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		return pf.inCmd && x.Name == "Output"
	case *ast.SelectorExpr:
		_, ok := x.X.(*ast.Ident)
		return ok && x.Sel.Name == "Output"
	}
	return false
}

// isJudgedCall reports a Formatter call that draws or judges a table, or a
// bare call to a function of the same package that makes one.
func isJudgedCall(pf *proseFile, call *ast.CallExpr, renders map[string]bool) bool {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		return judgedMethods[fun.Sel.Name] && isOutputRecv(pf, fun.X)
	case *ast.Ident:
		return renders[fun.Name]
	}
	return false
}

// isGateCall reports a SelectsAny or SelectSections call on the Formatter.
func isGateCall(pf *proseFile, e ast.Expr) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && gateMethods[sel.Sel.Name] && isOutputRecv(pf, sel.X)
}

// isGateTerm reports a selection result: the call itself, a variable holding
// it, an index into such a variable, or an || of those. A negation is not one.
func isGateTerm(pf *proseFile, e ast.Expr, gates map[string]bool) bool {
	e = ast.Unparen(e)
	if isGateCall(pf, e) {
		return true
	}
	switch x := e.(type) {
	case *ast.Ident:
		return gates[x.Name]
	case *ast.IndexExpr:
		id, ok := ast.Unparen(x.X).(*ast.Ident)
		return ok && gates[id.Name]
	case *ast.BinaryExpr:
		return x.Op == token.LOR && isGateTerm(pf, x.X, gates) && isGateTerm(pf, x.Y, gates)
	}
	return false
}

func isNegatedGateTerm(pf *proseFile, e ast.Expr, gates map[string]bool) bool {
	u, ok := ast.Unparen(e).(*ast.UnaryExpr)
	return ok && u.Op == token.NOT && isGateTerm(pf, u.X, gates)
}

// conjuncts splits a condition on &&, with parentheses stripped.
func conjuncts(e ast.Expr) []ast.Expr {
	e = ast.Unparen(e)
	if b, ok := e.(*ast.BinaryExpr); ok && b.Op == token.LAND {
		return append(conjuncts(b.X), conjuncts(b.Y)...)
	}
	return []ast.Expr{e}
}

// thenBranches returns the ifs whose body holds the node the stack leads to.
func thenBranches(stack []ast.Node) []*ast.IfStmt {
	var ifs []*ast.IfStmt
	for i := 0; i+1 < len(stack); i++ {
		if s, ok := stack[i].(*ast.IfStmt); ok && stack[i+1] == ast.Node(s.Body) {
			ifs = append(ifs, s)
		}
	}
	return ifs
}

// inJSONBranch reports a node in the body of an if that holds a non-negated
// <Output>.IsJSON() among its && conjuncts.
func inJSONBranch(pf *proseFile, stack []ast.Node) bool {
	for _, s := range thenBranches(stack) {
		for _, c := range conjuncts(s.Cond) {
			call, ok := c.(*ast.CallExpr)
			if !ok {
				continue
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "IsJSON" && isOutputRecv(pf, sel.X) {
				return true
			}
		}
	}
	return false
}

// gatedByCondition: the write is in the body of an if that holds a gate term
// among its && conjuncts.
func gatedByCondition(pf *proseFile, stack []ast.Node, gates map[string]bool) bool {
	for _, s := range thenBranches(stack) {
		for _, c := range conjuncts(s.Cond) {
			if isGateTerm(pf, c, gates) {
				return true
			}
		}
	}
	return false
}

// gatedByGuard: an earlier statement of an enclosing block is an if whose
// condition is only negated gate terms and whose body returns.
func gatedByGuard(pf *proseFile, stack []ast.Node, gates map[string]bool) bool {
	for i := 0; i+1 < len(stack); i++ {
		var list []ast.Stmt
		switch b := stack[i].(type) {
		case *ast.BlockStmt:
			list = b.List
		case *ast.CaseClause:
			list = b.Body
		case *ast.CommClause:
			list = b.Body
		default:
			continue
		}
		for _, stmt := range list {
			if ast.Node(stmt) == stack[i+1] {
				break
			}
			s, ok := stmt.(*ast.IfStmt)
			if !ok || !endsInReturn(s.Body) {
				continue
			}
			all := true
			for _, c := range conjuncts(s.Cond) {
				if !isNegatedGateTerm(pf, c, gates) {
					all = false
					break
				}
			}
			if all {
				return true
			}
		}
	}
	return false
}

func endsInReturn(b *ast.BlockStmt) bool {
	if b == nil || len(b.List) == 0 {
		return false
	}
	_, ok := b.List[len(b.List)-1].(*ast.ReturnStmt)
	return ok
}

// sentenceOnly: the write is outside an IsJSON branch, in the body of an if
// that returns and draws no table, and no table was judged before it.
func sentenceOnly(pf *proseFile, c proseCall, tableCalls []*ast.CallExpr) bool {
	if inJSONBranch(pf, c.stack) {
		return false
	}
	for _, t := range tableCalls {
		if t.Pos() < c.call.Pos() {
			return false
		}
	}
	for _, s := range thenBranches(c.stack) {
		if !endsInReturn(s.Body) {
			continue
		}
		draws := false
		for _, t := range tableCalls {
			if t.Pos() >= s.Body.Pos() && t.End() <= s.Body.End() {
				draws = true
				break
			}
		}
		if !draws {
			return true
		}
	}
	return false
}

func TestProseWritesFollowTheSelection(t *testing.T) {
	// A package test runs in its package directory, so the repository root is "..".
	root := ".."
	findings, stats, err := scanUngatedProse(root)
	require.NoError(t, err)

	for _, f := range findings {
		t.Errorf("%s: a line written to stdout in a function that draws a table must sit under a SelectsAny or SelectSections gate, or carry a proseGateAllow entry with a reason", f)
	}

	// The scan must have walked the real tree, not an empty or wrong directory.
	for _, anchor := range []string{
		"cmd/root.go",
		"cmd/guardrails/budget_rules.go",
		"cmd/guardrails/enforcement_rules.go",
		"cmd/billing/vcs_prs_by_org_unit.go",
	} {
		assert.Contains(t, stats.Scanned, anchor, "the scan did not read %s", anchor)
	}
	// And its matchers must have seen the writes it judges.
	assert.GreaterOrEqual(t, stats.Writes, 80, "too few stdout writes seen in functions that draw a table")
	assert.GreaterOrEqual(t, stats.Gated, 15, "too few gated stdout writes seen")

	problems, err := proseAllowanceMismatches(root, proseGateAllow)
	require.NoError(t, err)
	for _, p := range problems {
		t.Error(p)
	}

	t.Logf("prose scan: files=%d writes=%d gated=%d sentence-only=%d",
		len(stats.Scanned), stats.Writes, stats.Gated, stats.SentenceOnly)
}

// The scan reads files from disk, so it is proven against a planted tree:
// every shape it must report, and every shape it must accept.
func TestProseWritesFollowTheSelectionCatchesPlantedShapes(t *testing.T) {
	root := t.TempDir()
	plant := func(rel, src string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(src), 0o644))
	}
	// The planted files must parse, not compile.
	src := func(pkg, body string) string {
		return "package " + pkg + `

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/revenium/revenium-cli/cmd"
)

` + body
	}

	// Reported: one finding each.
	plant("cmd/a/caption.go", src("a", `func CaptionFirst(c *cobra.Command) error {
	fmt.Fprintln(c.OutOrStdout(), "Caption")
	return cmd.Output.Render(def, rows, nil)
}
`))
	plant("cmd/a/after_table.go", src("a", `func BlockAfterTable() error {
	w := cmd.Output.Writer()
	if err := cmd.Output.RenderTable(def, rows); err != nil {
		return err
	}
	fmt.Fprintln(w, "Block")
	return nil
}
`))
	plant("cmd/a/param.go", src("a", `func StampFirst(out io.Writer) error {
	fmt.Fprintf(out, "Stamp %d\n", 1)
	return cmd.Output.Render(def, rows, nil)
}
`))
	plant("cmd/a/negated.go", src("a", `func NegatedGate(c *cobra.Command) error {
	if !cmd.Output.SelectsAny(def, rows) {
		fmt.Fprintln(c.OutOrStdout(), "Nothing selected")
	}
	return cmd.Output.RenderTable(def, rows)
}
`))
	// An empty state after a table was drawn is not the whole output.
	plant("cmd/a/late_empty.go", src("a", `func LateEmptyState(c *cobra.Command) error {
	if err := cmd.Output.RenderTable(def, rows); err != nil {
		return err
	}
	if len(more) == 0 {
		fmt.Fprintln(c.OutOrStdout(), "No more rows.")
		return nil
	}
	return cmd.Output.RenderTable(def, more)
}
`))
	// The SelectsAny in the condition runs before the write, so the write
	// prints exactly when the table is refused.
	plant("cmd/a/guard_body.go", src("a", `func WriteInsideGuard(c *cobra.Command) error {
	if !cmd.Output.SelectsAny(def, rows) {
		fmt.Fprintln(c.OutOrStdout(), "Nothing selected")
		return nil
	}
	return cmd.Output.RenderTable(def, rows)
}
`))
	plant("cmd/a/aliased.go", `package a

import (
	f "fmt"

	"github.com/spf13/cobra"

	"github.com/revenium/revenium-cli/cmd"
)

func AliasedFmt(c *cobra.Command) error {
	f.Fprintln(c.OutOrStdout(), "Caption")
	return cmd.Output.Render(def, rows, nil)
}
`)
	// A same-package helper that renders makes its caller a table drawer.
	plant("cmd/b/helper.go", src("b", `func renderB() error {
	return cmd.Output.Render(def, rows, nil)
}
`))
	plant("cmd/b/caller.go", src("b", `func NewB() *cobra.Command {
	return &cobra.Command{
		RunE: func(c *cobra.Command, args []string) error {
			fmt.Fprintln(c.OutOrStdout(), "Caption")
			return renderB()
		},
	}
}
`))
	plant("cmd/inpkg.go", `package cmd

import "fmt"

func InPackage() error {
	fmt.Fprintln(Output.Writer(), "Caption")
	return Output.RenderTable(def, rows)
}
`)
	// An allowlisted function past its count: the first write is allowed,
	// the second is reported.
	deleteSrc := src("jobs", `func reportBulkDelete(c *cobra.Command) error {
	if err := cmd.Output.Render(def, rows, nil); err != nil {
		return err
	}
	fmt.Fprintln(c.OutOrStdout(), "Deleted 1 job.")
	fmt.Fprintln(c.OutOrStdout(), "Deleted again.")
	return nil
}
`)
	plant("cmd/jobs/delete.go", deleteSrc)
	// A same-package helper that draws no table writes the line for the
	// function that does: the call is the write, judged where it is made.
	plant("cmd/d/helper_after.go", src("d", `func footer(w io.Writer) {
	fmt.Fprintln(w, "Total: 5")
}

func HelperAfterTable(c *cobra.Command) error {
	if err := cmd.Output.RenderTable(def, rows); err != nil {
		return err
	}
	footer(c.OutOrStdout())
	return nil
}
`))
	// The same through two helpers, the outer one declared first.
	plant("cmd/d/helper_chain.go", src("d", `func outerFooter(w io.Writer) {
	innerFooter(w)
}

func innerFooter(w io.Writer) {
	fmt.Fprintf(w, "Total: %d\n", 5)
}

func HelperChain(c *cobra.Command) error {
	if err := cmd.Output.RenderTable(def, rows); err != nil {
		return err
	}
	outerFooter(c.OutOrStdout())
	return nil
}
`))
	// A local closure that writes to stdout: its call is the write.
	plant("cmd/d/closure_caption.go", src("d", `func ClosureCaption(c *cobra.Command) error {
	w := c.OutOrStdout()
	caption := func() {
		fmt.Fprintln(w, "Caption")
	}
	caption()
	return cmd.Output.RenderTable(def, rows)
}
`))
	// A literal invoked in place is judged the same way.
	plant("cmd/d/closure_invoked.go", src("d", `func ClosureInvoked(c *cobra.Command) error {
	func() {
		fmt.Fprintln(c.OutOrStdout(), "Caption")
	}()
	return cmd.Output.RenderTable(def, rows)
}
`))

	// Accepted: no finding.
	plant("cmd/c/gated.go", src("c", `func GatedConjunct(c *cobra.Command) error {
	if !cmd.Output.IsJSON() && cmd.Output.SelectsAny(def, rows) {
		fmt.Fprintln(c.OutOrStdout(), "Caption")
	}
	return cmd.Output.Render(def, rows, nil)
}
`))
	plant("cmd/c/guard.go", src("c", `func GuardReturn(c *cobra.Command) error {
	if !cmd.Output.SelectsAny(def, rows) {
		return nil
	}
	fmt.Fprintln(c.OutOrStdout(), "Caption")
	return cmd.Output.RenderTable(def, rows)
}
`))
	plant("cmd/c/sections.go", src("c", `func SectionsGuard() error {
	w := cmd.Output.Writer()
	draw := cmd.Output.SelectSections(first, second)
	if !draw[0] && !draw[1] {
		return nil
	}
	fmt.Fprintln(w, "(advisory)")
	if draw[0] {
		fmt.Fprintln(w, "Totals")
		if err := cmd.Output.RenderTable(def, rows); err != nil {
			return err
		}
	}
	return nil
}
`))
	plant("cmd/c/or_gate.go", src("c", `func OrGate(c *cobra.Command) error {
	draw := cmd.Output.SelectSections(first, second)
	if draw[0] || draw[1] {
		fmt.Fprintln(c.OutOrStdout(), "Heading")
	}
	return cmd.Output.RenderTable(def, rows)
}
`))
	plant("cmd/c/gate_var.go", src("c", `func GateVar(c *cobra.Command) error {
	show := cmd.Output.SelectsAny(def, rows)
	if show {
		fmt.Fprintln(c.OutOrStdout(), "Caption")
	}
	return cmd.Output.RenderTable(def, rows)
}
`))
	plant("cmd/c/empty.go", src("c", `func EmptyState(c *cobra.Command) error {
	if len(items) == 0 {
		if cmd.Output.IsJSON() {
			return cmd.Output.RenderJSON([]interface{}{})
		}
		fmt.Fprintln(c.OutOrStdout(), "No items found.")
		return nil
	}
	return cmd.Output.Render(def, rows, items)
}
`))
	plant("cmd/c/sentence.go", src("c", `func SentenceOnly(c *cobra.Command) error {
	if cmd.Output.IsJSON() {
		return cmd.Output.RenderJSON(v)
	}
	fmt.Fprintln(c.OutOrStdout(), v)
	return nil
}
`))
	plant("cmd/c/stderr.go", src("c", `func ToStderr(c *cobra.Command) error {
	fmt.Fprintln(c.ErrOrStderr(), "warning: partial answer")
	return cmd.Output.Render(def, rows, nil)
}
`))
	plant("cmd/c/no_table.go", src("c", `func NoTable(c *cobra.Command) error {
	fmt.Fprintln(c.OutOrStdout(), "Done.")
	return nil
}
`))
	caption := `func CaptionFirst(c *cobra.Command) error {
	fmt.Fprintln(c.OutOrStdout(), "Caption")
	return cmd.Output.Render(def, rows, nil)
}
`
	plant("cmd/c/x_test.go", src("c", caption))
	plant("cmd/c/testdata/x.go", src("c", caption))
	// Allowlisted at count 1, with exactly one ungated write.
	plant("cmd/jobs/economics_render.go", src("jobs", `func renderSection(w io.Writer, heading string) error {
	fmt.Fprintln(w, heading)
	return cmd.Output.RenderTable(def, rows)
}
`))
	// A writing helper given stderr writes nothing beside the table.
	plant("cmd/e/helper_stderr.go", src("e", `func note(w io.Writer) {
	fmt.Fprintln(w, "warning: partial answer")
}

func HelperToStderr(c *cobra.Command) error {
	if err := cmd.Output.RenderTable(def, rows); err != nil {
		return err
	}
	note(c.ErrOrStderr())
	return nil
}
`))
	// A helper that draws its own table is judged on its own, so passing it
	// stdout is not a write in its caller.
	plant("cmd/e/helper_draws.go", src("e", `func drawGated(w io.Writer) error {
	if !cmd.Output.SelectsAny(def, rows) {
		return nil
	}
	fmt.Fprintln(w, "Caption")
	return cmd.Output.RenderTable(def, rows)
}

func HelperDrawsTable(c *cobra.Command) error {
	return drawGated(c.OutOrStdout())
}
`))
	// A writing helper called under a gate is a gated write.
	plant("cmd/e/helper_gated.go", src("e", `func total(w io.Writer) {
	fmt.Fprintln(w, "Total: 5")
}

func GatedHelperCall(c *cobra.Command) error {
	if cmd.Output.SelectsAny(def, rows) {
		total(c.OutOrStdout())
	}
	return cmd.Output.RenderTable(def, rows)
}
`))
	// A writing closure called after a guard return is a gated write.
	plant("cmd/e/closure_gated.go", src("e", `func GatedClosure(c *cobra.Command) error {
	w := c.OutOrStdout()
	caption := func() {
		fmt.Fprintln(w, "Caption")
	}
	if !cmd.Output.SelectsAny(def, rows) {
		return nil
	}
	caption()
	return cmd.Output.RenderTable(def, rows)
}
`))

	findings, stats, err := scanUngatedProse(root)
	require.NoError(t, err)

	got := make([]string, 0, len(findings))
	for _, f := range findings {
		assert.Greater(t, f.Line, 0, "finding without a line: %s", f)
		got = append(got, f.Path+": "+f.Func)
	}
	sort.Strings(got)
	want := []string{
		"cmd/a/after_table.go: BlockAfterTable",
		"cmd/a/aliased.go: AliasedFmt",
		"cmd/a/caption.go: CaptionFirst",
		"cmd/a/guard_body.go: WriteInsideGuard",
		"cmd/a/late_empty.go: LateEmptyState",
		"cmd/a/negated.go: NegatedGate",
		"cmd/a/param.go: StampFirst",
		"cmd/b/caller.go: NewB (function literal)",
		"cmd/d/closure_caption.go: ClosureCaption",
		"cmd/d/closure_invoked.go: ClosureInvoked",
		"cmd/d/helper_after.go: HelperAfterTable",
		"cmd/d/helper_chain.go: HelperChain",
		"cmd/inpkg.go: InPackage",
		"cmd/jobs/delete.go: reportBulkDelete",
	}
	assert.Equal(t, want, got)

	// The allowance absorbed the first write, so the finding is the second.
	secondWrite := 1 + strings.Count(deleteSrc[:strings.Index(deleteSrc, `"Deleted again."`)], "\n")
	for _, f := range findings {
		if f.Path == "cmd/jobs/delete.go" {
			assert.Equal(t, secondWrite, f.Line, "the reported delete.go write should be the second one")
		}
	}

	// The accepted files were read and passed, not skipped; the test file and
	// testdata were never read.
	for _, rel := range []string{
		"cmd/c/gated.go", "cmd/c/guard.go", "cmd/c/sections.go", "cmd/c/or_gate.go",
		"cmd/c/gate_var.go", "cmd/c/empty.go", "cmd/c/sentence.go", "cmd/c/stderr.go",
		"cmd/c/no_table.go", "cmd/jobs/economics_render.go",
		"cmd/e/helper_stderr.go", "cmd/e/helper_draws.go", "cmd/e/helper_gated.go",
		"cmd/e/closure_gated.go",
	} {
		assert.Contains(t, stats.Scanned, rel)
	}
	assert.NotContains(t, stats.Scanned, "cmd/c/x_test.go")
	assert.NotContains(t, stats.Scanned, "cmd/c/testdata/x.go")

	// The accepted writes passed by the rule meant for them, not by being
	// unseen: nine under a gate or guard (GatedConjunct, GuardReturn, two in
	// SectionsGuard, OrGate, GateVar, drawGated's caption, the helper call in
	// GatedHelperCall and the closure call in GatedClosure) and one empty
	// state.
	assert.Equal(t, 9, stats.Gated, "gated writes")
	assert.Equal(t, 1, stats.SentenceOnly, "sentence-only writes")

	// The count check: an allowance matching the planted heading's one write
	// is clean, one that allows two is stale, and one with no reason is
	// reported as such.
	exact := map[string]map[string]proseAllowance{
		"cmd/jobs/economics_render.go": {"renderSection": {count: 1, reason: "section heading"}},
	}
	problems, err := proseAllowanceMismatches(root, exact)
	require.NoError(t, err)
	assert.Empty(t, problems)

	overCounted := map[string]map[string]proseAllowance{
		"cmd/jobs/economics_render.go": {"renderSection": {count: 2, reason: "section heading"}},
	}
	problems, err = proseAllowanceMismatches(root, overCounted)
	require.NoError(t, err)
	assert.Equal(t, []string{"allowlist entry cmd/jobs/economics_render.go renderSection allows 2 ungated writes but the function has 1"}, problems)

	noReason := map[string]map[string]proseAllowance{
		"cmd/jobs/economics_render.go": {"renderSection": {count: 1}},
	}
	problems, err = proseAllowanceMismatches(root, noReason)
	require.NoError(t, err)
	assert.Equal(t, []string{"allowlist entry cmd/jobs/economics_render.go renderSection has no reason"}, problems)
}
