// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 NewTec GmbH

// lobster-go extracts explicitly annotated Go functions and test evidence for LOBSTER.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// location identifies the source position of a LOBSTER item.
type location struct {
	Kind   string `json:"kind"`
	File   string `json:"file"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

// item is a single traceable entry in a LOBSTER document, such as an
// implementation, a test definition or a test execution.
type item struct {
	Tag        string   `json:"tag"`
	Location   location `json:"location"`
	Name       string   `json:"name"`
	Refs       []string `json:"refs"`
	JustUp     []string `json:"just_up"`
	JustDown   []string `json:"just_down"`
	JustGlobal []string `json:"just_global"`
	Language   string   `json:"language,omitempty"`
	Framework  string   `json:"framework,omitempty"`
	Kind       string   `json:"kind"`
	Status     *string  `json:"status,omitempty"`
}

// document is the top-level structure of a LOBSTER JSON file.
type document struct {
	Data      []item `json:"data"`
	Generator string `json:"generator"`
	Schema    string `json:"schema"`
	Version   int    `json:"version"`
}

// source is an annotated declaration found in the Go sources, together with
// its package and whether it was declared in a test file.
type source struct {
	Item    item
	Package string
	Test    bool
}

// event holds the fields of a "go test -json" event that are relevant for
// determining test results.
type event struct {
	Action  string
	Package string
	Test    string
}

// stringsFlag is a repeatable command line flag that collects all given values.
type stringsFlag []string

// String returns the collected values as a comma-separated list.
func (s *stringsFlag) String() string { return strings.Join(*s, ",") }

// Set appends value to the collected values.
func (s *stringsFlag) Set(value string) error {
	*s = append(*s, value)
	return nil
}

// main runs lobster-go and exits with status 1 on error.
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "lobster-go:", err)
		os.Exit(1)
	}
}

// run parses the command line, extracts annotated declarations and test
// results, and writes the code, test definition and test result LOBSTER
// documents to the output directory.
func run() error {
	root := flag.String("root", ".", "Go module root")
	out := flag.String("out", ".", "output directory")
	prefix := flag.String("source-prefix", ".", "source path prefix relative to report configuration")
	var results stringsFlag
	flag.Var(&results, "results", "go test -json output file (repeatable)")
	flag.Parse()
	if flag.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	sources, err := extract(*root, *prefix)
	if err != nil {
		return err
	}
	statuses, err := readResults(results)
	if err != nil {
		return err
	}
	code, definitions, executions := makeDocuments(sources, statuses)
	if err := os.MkdirAll(*out, 0755); err != nil {
		return err
	}
	for _, file := range []struct {
		name string
		doc  document
	}{
		{"go-code-lobster.json", code},
		{"go-test-definitions-lobster.json", definitions},
		{"go-test-results-lobster.json", executions},
	} {
		data, err := json.MarshalIndent(file.doc, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(*out, file.name), append(data, '\n'), 0644); err != nil {
			return err
		}
	}
	return nil
}

// extract walks the Go module at root and collects all annotated functions and
// structs, reporting their file locations relative to prefix. It returns any
// sources collected before a traversal or extraction error.
func extract(root, prefix string) ([]source, error) {
	module, err := readModule(root)
	if err != nil {
		return nil, err
	}
	extractor := sourceExtractor{
		root: root, prefix: prefix, module: module, seen: map[string]int{},
	}
	err = filepath.WalkDir(root, extractor.walk)
	return extractor.sources, err
}

// readModule returns the module path declared in the go.mod file in root.
func readModule(root string) (string, error) {
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(mod), "\n") {
		if index := strings.Index(line, "//"); index >= 0 {
			line = line[:index]
		}
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "module" {
			module := strings.Trim(fields[1], `"`)
			if module != "" {
				return module, nil
			}
			break
		}
	}
	return "", errors.New("go.mod has no module directive")
}

// sourceExtractor collects annotated declarations while walking a module.
type sourceExtractor struct {
	root, prefix, module string
	// seen maps identities across both functions and structs to their index in sources.
	seen    map[string]int
	sources []source
}

// walk is a fs.WalkDirFunc that extracts every Go file of the module. It skips
// hidden, underscore-prefixed, vendor and testdata directories as well as
// nested modules, like the go tool does.
func (e *sourceExtractor) walk(filename string, entry os.DirEntry, walkErr error) error {
	if walkErr != nil {
		return walkErr
	}
	if entry.IsDir() {
		if filename != e.root && (strings.HasPrefix(entry.Name(), ".") ||
			strings.HasPrefix(entry.Name(), "_") || entry.Name() == "vendor" || entry.Name() == "testdata") {
			return filepath.SkipDir
		}
		if filename != e.root {
			if _, err := os.Stat(filepath.Join(filename, "go.mod")); err == nil {
				return filepath.SkipDir
			} else if !os.IsNotExist(err) {
				return err
			}
		}
		return nil
	}
	if !strings.HasSuffix(entry.Name(), ".go") {
		return nil
	}
	return e.extractFile(filename)
}

// extractFile parses the Go file filename and collects its annotated top-level
// functions and, outside of test files, its annotated structs.
func (e *sourceExtractor) extractFile(filename string) error {
	rel, err := filepath.Rel(e.root, filename)
	if err != nil {
		return err
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, nil, parser.ParseComments)
	if err != nil {
		return fmt.Errorf("%s: %w", filename, err)
	}
	pkg := e.module
	if dir := filepath.ToSlash(filepath.Dir(rel)); dir != "." {
		pkg += "/" + dir
	}
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			if err := e.extractFunction(filename, rel, pkg, fset, file, decl); err != nil {
				return err
			}
		case *ast.GenDecl:
			// Structs in test files are fixtures, not implementation evidence.
			if strings.HasSuffix(filename, "_test.go") {
				continue
			}
			for _, spec := range decl.Specs {
				typeSpec, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				if _, ok := typeSpec.Type.(*ast.StructType); !ok {
					continue
				}
				if err := e.extractStruct(filename, rel, pkg, fset, file, decl, typeSpec); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// extractFunction collects decl if its doc comment or body contains
// annotations. Annotated functions in test files must be Test functions.
func (e *sourceExtractor) extractFunction(filename, rel, pkg string, fset *token.FileSet, file *ast.File, decl *ast.FuncDecl) error {
	groups := []*ast.CommentGroup{}
	if decl.Doc != nil {
		groups = append(groups, decl.Doc)
	}
	if decl.Body != nil {
		groups = appendCommentsWithin(groups, file.Comments, decl.Body)
	}
	refs, justUp, err := extractAnnotations(fset, groups)
	if err != nil {
		return err
	}
	if len(refs) == 0 && len(justUp) == 0 {
		return nil
	}
	name := decl.Name.Name
	isTest := strings.HasSuffix(filename, "_test.go")
	if isTest && !isTestFunction(file, decl) {
		return fmt.Errorf("%s: annotated test must be a top-level Test function", fset.Position(decl.Pos()))
	}
	if decl.Recv != nil {
		var receiver strings.Builder
		if err := format.Node(&receiver, fset, decl.Recv.List[0].Type); err != nil {
			return err
		}
		name = receiver.String() + "." + name
	}
	e.addSource(rel, pkg, name, "Function", isTest, fset.Position(decl.Pos()), refs, justUp)
	return nil
}

// extractStruct collects the struct type spec if its declaration, its doc
// comment or its fields contain annotations.
func (e *sourceExtractor) extractStruct(filename, rel, pkg string, fset *token.FileSet, file *ast.File, decl *ast.GenDecl, spec *ast.TypeSpec) error {
	groups := []*ast.CommentGroup{}
	// A grouped declaration's doc comment applies to each of its structs.
	if decl.Doc != nil {
		groups = append(groups, decl.Doc)
	}
	if spec.Doc != nil {
		groups = append(groups, spec.Doc)
	}
	groups = appendCommentsWithin(groups, file.Comments, spec)
	refs, justUp, err := extractAnnotations(fset, groups)
	if err != nil {
		return err
	}
	if len(refs) == 0 && len(justUp) == 0 {
		return nil
	}
	e.addSource(rel, pkg, spec.Name.Name, "Struct", false, fset.Position(spec.Pos()), refs, justUp)
	return nil
}

// appendCommentsWithin appends to groups all comment groups from comments that
// lie entirely within node.
func appendCommentsWithin(groups, comments []*ast.CommentGroup, node ast.Node) []*ast.CommentGroup {
	for _, group := range comments {
		if group.Pos() >= node.Pos() && group.End() <= node.End() {
			groups = append(groups, group)
		}
	}
	return groups
}

// addSource records an annotated declaration. It merges an identity seen before,
// such as declarations selected by different build constraints or multiple init
// functions, into its first occurrence.
func (e *sourceExtractor) addSource(rel, pkg, name, kind string, isTest bool, pos token.Position, refs, justUp []string) {
	key := pkg + ":" + name
	if index, ok := e.seen[key]; ok {
		existing := &e.sources[index].Item
		existing.Refs = appendMissing(existing.Refs, refs)
		existing.JustUp = appendMissing(existing.JustUp, justUp)
		return
	}
	e.seen[key] = len(e.sources)
	e.sources = append(e.sources, source{
		Item: item{
			Location: location{"file", path.Join(filepath.ToSlash(e.prefix), filepath.ToSlash(rel)), pos.Line, pos.Column},
			Name:     key, Refs: refs, JustUp: justUp, JustDown: []string{}, JustGlobal: []string{},
			Kind: kind,
		},
		Package: pkg, Test: isTest,
	})
}

// appendMissing appends each of additions to values unless it is already present.
func appendMissing(values, additions []string) []string {
	for _, value := range additions {
		if !slices.Contains(values, value) {
			values = append(values, value)
		}
	}
	return values
}

// extractAnnotations returns the requirement references from "lobster-trace:"
// and the justifications from "lobster-exclude:" annotations in groups. It
// rejects empty annotations and malformed references.
func extractAnnotations(fset *token.FileSet, groups []*ast.CommentGroup) ([]string, []string, error) {
	// Empty slices keep "refs" and "just_up" as [] rather than null in the output.
	refs := []string{}
	justUp := []string{}
	for _, group := range groups {
		for _, comment := range group.List {
			line := strings.TrimSpace(comment.Text)
			line = strings.TrimPrefix(line, "//")
			line = strings.TrimPrefix(line, "/*")
			line = strings.TrimSuffix(line, "*/")
			line = strings.TrimSpace(line)

			if index := strings.Index(line, "lobster-trace:"); index >= 0 {
				value := strings.TrimSpace(line[index+len("lobster-trace:"):])
				if value == "" {
					return nil, nil, fmt.Errorf("%s: empty lobster-trace annotation", fset.Position(comment.Pos()))
				}
				for _, ref := range strings.Fields(value) {
					ref = strings.TrimSuffix(ref, ",")
					if ref == "" || strings.ContainsAny(ref, " \t@") || !strings.Contains(ref, ".") {
						return nil, nil, fmt.Errorf("%s: invalid tracing reference %q", fset.Position(comment.Pos()), ref)
					}
					refs = append(refs, "req "+ref)
				}
			}

			if index := strings.Index(line, "lobster-exclude:"); index >= 0 {
				justification := strings.TrimSpace(line[index+len("lobster-exclude:"):])
				if justification == "" {
					return nil, nil, fmt.Errorf("%s: empty lobster-exclude annotation", fset.Position(comment.Pos()))
				}
				justUp = append(justUp, justification)
			}
		}
	}
	return refs, justUp, nil
}

// isTestFunction reports whether fn is a test function that "go test" runs,
// that is a non-generic top-level TestXxx function taking a single *testing.T
// parameter and returning nothing. TestMain is not a test function.
func isTestFunction(file *ast.File, fn *ast.FuncDecl) bool {
	name := fn.Name.Name
	if fn.Recv != nil || !strings.HasPrefix(name, "Test") || name == "TestMain" {
		return false
	}
	if suffix := strings.TrimPrefix(name, "Test"); suffix != "" {
		first, _ := utf8.DecodeRuneInString(suffix)
		if unicode.IsLower(first) {
			return false
		}
	}
	if fn.Type.TypeParams != nil || fn.Type.Params.NumFields() != 1 ||
		(fn.Type.Results != nil && fn.Type.Results.NumFields() != 0) {
		return false
	}
	if len(fn.Type.Params.List[0].Names) > 1 {
		return false
	}
	ptr, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || importPath != "testing" {
			continue
		}
		name := "testing"
		if spec.Name != nil {
			name = spec.Name.Name
		}
		if name == "." {
			id, ok := ptr.X.(*ast.Ident)
			return ok && id.Name == "T"
		}
		selector, ok := ptr.X.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "T" {
			return false
		}
		pkg, ok := selector.X.(*ast.Ident)
		return ok && pkg.Name == name
	}
	return false
}

// readResults reads the "go test -json" output files and returns the status of
// each top-level test, keyed by "package:TestName".
func readResults(files []string) (map[string]string, error) {
	// Any failure or skipped subtest overrides a pass, even across repeated runs.
	statuses := map[string]string{}
	for _, filename := range files {
		f, err := os.Open(filename)
		if err != nil {
			return nil, err
		}
		err = readResult(f, statuses)
		closeErr := f.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filename, err)
		}
		if closeErr != nil {
			return nil, closeErr
		}
	}
	return statuses, nil
}

// readResult reads "go test -json" output from r and merges the resulting test
// statuses into statuses. A test is "ok" only if it and its package ran to
// completion without failures or skips; a "fail" is never overridden by a
// later result.
func readResult(r io.Reader, statuses map[string]string) error {
	// testRun tracks the events of a top-level test and its subtests.
	type testRun struct {
		active  map[string]int
		started bool
		invalid bool
		failed  bool
		skipped bool
	}
	runs := map[string]*testRun{}
	packages := map[string]int{}
	packageStarted := map[string]bool{}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 16*1024*1024)
	line := 0
	for scanner.Scan() {
		line++
		var ev event
		if err := json.Unmarshal(scanner.Bytes(), &ev); err != nil {
			return fmt.Errorf("line %d: invalid test JSON: %w", line, err)
		}
		if ev.Package == "" {
			continue
		}
		if ev.Test == "" {
			switch ev.Action {
			case "start":
				packages[ev.Package]++
				packageStarted[ev.Package] = true
			case "pass", "fail", "skip":
				packages[ev.Package]--
			}
			continue
		}
		test := strings.SplitN(ev.Test, "/", 2)[0]
		key := ev.Package + ":" + test
		if runs[key] == nil {
			runs[key] = &testRun{active: map[string]int{}}
		}
		run := runs[key]
		switch ev.Action {
		case "run":
			run.active[ev.Test]++
			if ev.Test == test {
				run.started = true
			}
		case "pass", "fail", "skip":
			if run.active[ev.Test] == 0 {
				run.invalid = true
			} else {
				run.active[ev.Test]--
			}
			run.failed = run.failed || ev.Action == "fail"
			run.skipped = run.skipped || ev.Action == "skip"
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	for key, run := range runs {
		status := "ok"
		if run.failed {
			status = "fail"
		} else {
			pkg := strings.SplitN(key, ":", 2)[0]
			if run.skipped || !run.started || run.invalid || !packageStarted[pkg] || packages[pkg] != 0 {
				status = "not run"
			}
			for _, active := range run.active {
				if active != 0 {
					status = "not run"
				}
			}
		}
		if previous := statuses[key]; previous == "fail" || (previous == "not run" && status == "ok") {
			continue
		}
		statuses[key] = status
	}
	return nil
}

// makeDocuments converts sources into the code, test definition and test
// result LOBSTER documents. Tests without a status in statuses are "not run".
func makeDocuments(sources []source, statuses map[string]string) (document, document, document) {
	code := document{Data: []item{}, Generator: "lobster-go", Schema: "lobster-imp-trace", Version: 3}
	defs := document{Data: []item{}, Generator: "lobster-go", Schema: "lobster-act-trace", Version: 3}
	runs := document{Data: []item{}, Generator: "lobster-go", Schema: "lobster-act-trace", Version: 3}
	for _, src := range sources {
		it := src.Item
		if !src.Test {
			it.Tag, it.Language = "go "+it.Name, "Go"
			code.Data = append(code.Data, it)
			continue
		}
		it.Tag, it.Framework, it.Kind = "gotest "+it.Name, "Go testing", "test definition"
		defs.Data = append(defs.Data, it)
		it.Tag, it.Kind = "gorun "+it.Name, "test"
		status := statuses[it.Name]
		if status == "" {
			status = "not run"
		}
		it.Status = &status
		runs.Data = append(runs.Data, it)
	}
	for _, doc := range []*document{&code, &defs, &runs} {
		sort.Slice(doc.Data, func(i, j int) bool { return doc.Data[i].Tag < doc.Data[j].Tag })
	}
	return code, defs, runs
}
