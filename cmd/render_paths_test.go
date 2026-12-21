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

// Command output goes through the Formatter, which applies --fields to every
// JSON document and table it renders. A command that writes to stdout some
// other way (its own encoder, its own table, os.Stdout, a bare fmt.Print)
// prints around that filter, and --fields silently stops working for it.
// The scan below forbids those constructs in cmd/ and internal/, outside
// internal/output, where the Formatter itself lives.

// bypassFinding is one construct that can write to stdout without the field filter.
type bypassFinding struct {
	Path      string // repository-relative, slash-separated
	Line      int
	Construct string
}

func (f bypassFinding) String() string {
	return fmt.Sprintf("%s:%d: %s", f.Path, f.Line, f.Construct)
}

// bypassAllowance lets a file use one construct exactly count times. Uses are
// matched in line order: the first count of them pass, and every further use
// is a finding, so an allowlisted file is never a blanket exemption.
type bypassAllowance struct {
	count  int
	reason string // why the output is not API data that --fields governs
}

// renderBypassAllow maps a repository-relative path to the constructs it may
// use, each with how many call sites it may have and why.
var renderBypassAllow = map[string]map[string]bypassAllowance{
	"cmd/schema.go": {
		"json.NewEncoder": {count: 1, reason: "schema prints CLI metadata, not API data, through its own encoder"},
	},
	"cmd/jobs/economics_set.go": {
		"json.MarshalIndent": {count: 1, reason: "table-mode dry-run preview of the request body, not API data"},
	},
	"internal/api/client.go": {
		"json.Marshal": {count: 1, reason: "marshals the request body sent to the API; the bytes never reach stdout"},
	},
}

// allowanceMismatches checks each allowance against the file it names and
// reports every one that has no reason or whose count differs from the
// file's actual number of uses. A count above the actual one is stale: it
// would let a later bypass at that path through unnoticed. A count below it
// also shows up as scan findings.
func allowanceMismatches(root string, allow map[string]map[string]bypassAllowance) ([]string, error) {
	paths := make([]string, 0, len(allow))
	for path := range allow {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	var problems []string
	for _, path := range paths {
		raw, err := fileRenderBypasses(filepath.Join(root, filepath.FromSlash(path)), path)
		if err != nil {
			return nil, fmt.Errorf("allowlisted file %s: %w", path, err)
		}
		actual := map[string]int{}
		for _, f := range raw {
			actual[f.Construct]++
		}
		constructs := make([]string, 0, len(allow[path]))
		for construct := range allow[path] {
			constructs = append(constructs, construct)
		}
		sort.Strings(constructs)
		for _, construct := range constructs {
			a := allow[path][construct]
			if a.reason == "" {
				problems = append(problems, fmt.Sprintf("allowlist entry %s %s has no reason", path, construct))
			}
			if a.count != actual[construct] {
				problems = append(problems, fmt.Sprintf("allowlist entry %s %s allows %d uses but the file has %d",
					path, construct, a.count, actual[construct]))
			}
		}
	}
	return problems, nil
}

// applyAllowances drops the allowed call sites from one file's raw findings
// and returns the rest in line order.
func applyAllowances(found []bypassFinding) []bypassFinding {
	sorted := append([]bypassFinding(nil), found...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Line < sorted[j].Line })
	used := map[string]int{}
	var kept []bypassFinding
	for _, f := range sorted {
		if allow, ok := renderBypassAllow[f.Path][f.Construct]; ok && used[f.Construct] < allow.count {
			used[f.Construct]++
			continue
		}
		kept = append(kept, f)
	}
	return kept
}

const (
	lipglossTableImport = "charm.land/lipgloss/v2/table"
	tabwriterImport     = "text/tabwriter"
)

// bypassSelectors maps an import path and a selected name to the construct
// reported for it, so an aliased import is reported under its usual name.
// json.Marshal is watched alongside the encoders: a marshalled value written
// to stdout is as unfiltered as one written through an encoder.
var bypassSelectors = map[string]map[string]string{
	"encoding/json": {"NewEncoder": "json.NewEncoder", "MarshalIndent": "json.MarshalIndent", "Marshal": "json.Marshal"},
	"os":            {"Stdout": "os.Stdout"},
	"fmt":           {"Print": "fmt.Print", "Printf": "fmt.Printf", "Println": "fmt.Println"},
}

func scanRenderBypasses(root string) ([]bypassFinding, []string, error) {
	var findings []bypassFinding
	var scanned []string
	for _, top := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				// internal/output is the Formatter; testdata is never compiled.
				if rel == "internal/output" || d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
				return nil
			}
			found, err := fileRenderBypasses(path, rel)
			if err != nil {
				return err
			}
			scanned = append(scanned, rel)
			findings = append(findings, applyAllowances(found)...)
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	sort.SliceStable(findings, func(i, j int) bool {
		if findings[i].Path != findings[j].Path {
			return findings[i].Path < findings[j].Path
		}
		return findings[i].Line < findings[j].Line
	})
	sort.Strings(scanned)
	return findings, scanned, nil
}

// fileRenderBypasses parses one Go file and reports every bypass construct in
// it, before the allowlist is applied. rel is the file's repository-relative
// slash path, used in findings and to recognise internal/dryrun.
func fileRenderBypasses(path, rel string) ([]bypassFinding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}

	var found []bypassFinding
	report := func(pos token.Pos, construct string) {
		found = append(found, bypassFinding{Path: rel, Line: fset.Position(pos).Line, Construct: construct})
	}

	// The file's local name for each watched package, so `enc "encoding/json"`
	// followed by enc.NewEncoder is still caught.
	localPkg := map[string]string{}
	for _, imp := range file.Imports {
		importPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return nil, fmt.Errorf("%s: bad import path %s: %w", rel, imp.Path.Value, err)
		}
		if importPath == lipglossTableImport || importPath == tabwriterImport {
			report(imp.Pos(), importPath)
			continue
		}
		if _, watched := bypassSelectors[importPath]; !watched {
			continue
		}
		local := importPath[strings.LastIndex(importPath, "/")+1:]
		if imp.Name != nil {
			local = imp.Name.Name
		}
		if local == "_" || local == "." {
			continue
		}
		localPkg[local] = importPath
	}

	sanctionedUnfiltered := strings.HasPrefix(rel, "internal/dryrun/")
	ast.Inspect(file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if sel.Sel.Name == "RenderJSONUnfiltered" && !sanctionedUnfiltered {
			report(sel.Sel.Pos(), "RenderJSONUnfiltered")
		}
		pkgIdent, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		importPath, ok := localPkg[pkgIdent.Name]
		if !ok {
			return true
		}
		if construct, ok := bypassSelectors[importPath][sel.Sel.Name]; ok {
			report(sel.Pos(), construct)
		}
		return true
	})
	return found, nil
}

func TestNoUnfilteredRenderPaths(t *testing.T) {
	// A package test runs in its package directory, so the repository root is "..".
	root := ".."
	findings, scanned, err := scanRenderBypasses(root)
	require.NoError(t, err)

	for _, f := range findings {
		t.Errorf("%s: write it through cmd.Output (Render, RenderJSON or RenderTable) so --fields applies", f)
	}

	// The scan must have walked the real tree, not an empty or wrong directory.
	for _, anchor := range []string{"cmd/root.go", "cmd/schema.go", "internal/dryrun/dryrun.go"} {
		assert.Contains(t, scanned, anchor, "the scan did not read %s", anchor)
	}

	// Every allowance must match the file exactly: one larger than the file's
	// real count would let a later bypass at that path through unnoticed.
	problems, err := allowanceMismatches(root, renderBypassAllow)
	require.NoError(t, err)
	for _, p := range problems {
		t.Error(p)
	}

	_, err = os.Stat(filepath.Join(root, "internal", "output"))
	require.NoError(t, err, "internal/output should exist; the exclusion would otherwise hide nothing")
}

// The scan reads files from disk, so it is proven against a planted tree:
// every construct it must catch, plus the files it must leave alone.
func TestNoUnfilteredRenderPathsCatchesPlantedViolations(t *testing.T) {
	root := t.TempDir()
	plant := func(rel, src string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(src), 0o644))
	}

	// One violation per file.
	plant("cmd/a/encoder.go", "package a\n\nimport \"encoding/json\"\n\nfunc F() { _ = json.NewEncoder(nil) }\n")
	plant("cmd/a/marshal.go", "package a\n\nimport \"encoding/json\"\n\nfunc G() { _, _ = json.MarshalIndent(1, \"\", \" \") }\n")
	plant("cmd/a/table_import.go", "package a\n\nimport \"charm.land/lipgloss/v2/table\"\n\nfunc H() { _ = table.New() }\n")
	plant("cmd/a/tabwriter_import.go", "package a\n\nimport \"text/tabwriter\"\n\nfunc I() { _ = tabwriter.NewWriter(nil, 0, 0, 0, ' ', 0) }\n")
	plant("cmd/a/stdout.go", "package a\n\nimport \"os\"\n\nfunc J() { _ = os.Stdout }\n")
	plant("cmd/a/print.go", "package a\n\nimport \"fmt\"\n\nfunc K() { fmt.Print(\"x\") }\n")
	plant("cmd/a/printf.go", "package a\n\nimport \"fmt\"\n\nfunc L() { fmt.Printf(\"%d\", 1) }\n")
	plant("cmd/a/println.go", "package a\n\nimport \"fmt\"\n\nfunc M() { fmt.Println(\"x\") }\n")
	plant("cmd/a/unfiltered.go", "package a\n\ntype r interface{ RenderJSONUnfiltered(interface{}) error }\n\nfunc N(f r) error { return f.RenderJSONUnfiltered(nil) }\n")
	// An aliased import is reported under the usual name.
	plant("cmd/a/aliased.go", "package a\n\nimport enc \"encoding/json\"\n\nfunc O() { _ = enc.NewEncoder(nil) }\n")
	// Marshalled bytes written out are as unfiltered as an encoder.
	plant("cmd/a/marshal_plain.go", `package a

import (
	"encoding/json"
	"io"
)

func U(w io.Writer, v interface{}) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}
`)

	// An allowlisted file past its count: schema.go may have one encoder, so
	// the second one (line 10) is reported.
	plant("cmd/schema.go", "package cmd\n\nimport (\n\t\"encoding/json\"\n\t\"io\"\n)\n\nfunc P(w io.Writer) { _ = json.NewEncoder(w) }\n\nfunc P2(w io.Writer) { _ = json.NewEncoder(w) }\n")

	// Allowlisted at their allowlisted paths, excluded, or test-only.
	plant("cmd/jobs/economics_set.go", "package jobs\n\nimport \"encoding/json\"\n\nfunc Q() { _, _ = json.MarshalIndent(1, \"\", \" \") }\n")
	plant("internal/api/client.go", `package api

import (
	"bytes"
	"encoding/json"
)

func Do(body interface{}) (*bytes.Reader, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return bytes.NewReader(b), nil
}
`)
	plant("internal/output/x.go", "package output\n\nimport \"os\"\n\nfunc R() { _ = os.Stdout }\n")
	plant("internal/dryrun/dryrun.go", "package dryrun\n\ntype r interface{ RenderJSONUnfiltered(interface{}) error }\n\nfunc S(f r) error { return f.RenderJSONUnfiltered(nil) }\n")
	plant("cmd/a/b_test.go", "package a\n\nimport \"os\"\n\nfunc T() { _ = os.Stdout }\n")

	findings, scanned, err := scanRenderBypasses(root)
	require.NoError(t, err)

	got := make([]string, 0, len(findings))
	for _, f := range findings {
		assert.Greater(t, f.Line, 0, "finding without a line: %s", f)
		got = append(got, f.Path+": "+f.Construct)
	}
	sort.Strings(got)
	want := []string{
		"cmd/a/aliased.go: json.NewEncoder",
		"cmd/a/encoder.go: json.NewEncoder",
		"cmd/a/marshal.go: json.MarshalIndent",
		"cmd/a/marshal_plain.go: json.Marshal",
		"cmd/a/print.go: fmt.Print",
		"cmd/a/printf.go: fmt.Printf",
		"cmd/a/println.go: fmt.Println",
		"cmd/a/stdout.go: os.Stdout",
		"cmd/a/table_import.go: charm.land/lipgloss/v2/table",
		"cmd/a/tabwriter_import.go: text/tabwriter",
		"cmd/a/unfiltered.go: RenderJSONUnfiltered",
		"cmd/schema.go: json.NewEncoder",
	}
	assert.Equal(t, want, got)

	// The allowance absorbed the first encoder, so the finding is the second.
	for _, f := range findings {
		if f.Path == "cmd/schema.go" {
			assert.Equal(t, 10, f.Line, "the reported schema.go encoder should be the second call site")
		}
	}

	// The allowlisted files were read and passed, not skipped; the excluded
	// directory and the test file were never read.
	assert.Contains(t, scanned, "cmd/schema.go")
	assert.Contains(t, scanned, "cmd/jobs/economics_set.go")
	assert.Contains(t, scanned, "internal/api/client.go")
	assert.Contains(t, scanned, "internal/dryrun/dryrun.go")
	assert.NotContains(t, scanned, "internal/output/x.go")
	assert.NotContains(t, scanned, "cmd/a/b_test.go")

	// The count check: an allowance matching the planted client's one marshal
	// is clean, and one that allows two is reported as stale.
	exact := map[string]map[string]bypassAllowance{
		"internal/api/client.go": {"json.Marshal": {count: 1, reason: "request body"}},
	}
	problems, err := allowanceMismatches(root, exact)
	require.NoError(t, err)
	assert.Empty(t, problems)

	overCounted := map[string]map[string]bypassAllowance{
		"internal/api/client.go": {"json.Marshal": {count: 2, reason: "request body"}},
	}
	problems, err = allowanceMismatches(root, overCounted)
	require.NoError(t, err)
	assert.Equal(t, []string{"allowlist entry internal/api/client.go json.Marshal allows 2 uses but the file has 1"}, problems)
}
