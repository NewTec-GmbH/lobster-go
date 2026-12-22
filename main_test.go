// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 NewTec GmbH

package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestExtractFunctionsAndTests verifies that annotated functions and tests are
// split into the code, test definition and test result documents, and that
// underscore-prefixed directories are skipped.
func TestExtractFunctionsAndTests(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod":                "module example.com/project\n\ngo 1.22\n",
		"service.go":            "package project\n// lobster-trace: SweReqs.one\nfunc Serve() {}\n",
		"service_test.go":       "package project\nimport \"testing\"\n// lobster-trace: SweReqs.one SweReqs.two\nfunc TestServe(t *testing.T) {}\n",
		"_build/copied_test.go": "package project\nimport \"testing\"\n// lobster-trace: SweReqs.one\nfunc TestCopied(t *testing.T) {}\n",
	}
	for name, contents := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
	sources, err := extract(root, "../..")
	if err != nil {
		t.Fatal(err)
	}
	code, defs, runs := makeDocuments(sources, nil)
	if len(code.Data) != 1 || len(defs.Data) != 1 || len(runs.Data) != 1 {
		t.Fatalf("unexpected document lengths: %d %d %d", len(code.Data), len(defs.Data), len(runs.Data))
	}
	if code.Data[0].Tag != "go example.com/project:Serve" || code.Data[0].Location.File != "../../service.go" {
		t.Fatalf("unexpected code: %+v", code.Data[0])
	}
	if len(defs.Data[0].Refs) != 2 || defs.Data[0].Refs[1] != "req SweReqs.two" {
		t.Fatalf("unexpected refs: %v", defs.Data[0].Refs)
	}
	if *runs.Data[0].Status != "not run" {
		t.Fatalf("missing result should be not run: %+v", runs.Data[0])
	}
}

// TestExtractStructsAndJustifications verifies that annotated structs are
// extracted and that annotations inside function bodies are honored.
func TestExtractStructsAndJustifications(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/project\n"), 0644); err != nil {
		t.Fatal(err)
	}
	source := `package project

// lobster-trace: SweReqs.one SweReqs.two
type Example struct {
	Value int
}

func Serve() {
	// lobster-trace: SweReqs.three
	// lobster-exclude: No requirement covers this fallback behavior.
	_ = 1
}
`
	if err := os.WriteFile(filepath.Join(root, "service.go"), []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	sources, err := extract(root, ".")
	if err != nil {
		t.Fatal(err)
	}
	code, _, _ := makeDocuments(sources, nil)
	if len(code.Data) != 2 {
		t.Fatalf("unexpected code items: %+v", code.Data)
	}
	var gotStruct, gotFunction item
	for _, it := range code.Data {
		if it.Kind == "Struct" {
			gotStruct = it
		} else {
			gotFunction = it
		}
	}
	if gotStruct.Name != "example.com/project:Example" || len(gotStruct.Refs) != 2 {
		t.Fatalf("unexpected struct: %+v", gotStruct)
	}
	if gotFunction.Kind != "Function" || len(gotFunction.JustUp) != 1 {
		t.Fatalf("unexpected function: %+v", gotFunction)
	}
}

// TestExtractNestedDeclarationsAndSkippedDirectories verifies grouped type
// declarations, methods, renamed testing imports and the ignored test file
// structs, as well as the directories and nested modules the walk skips.
func TestExtractNestedDeclarationsAndSkippedDirectories(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/project\n",
		"sub/source.go": `package sub
// lobster-trace: R.group
type (
	// lobster-exclude: specific reason
	Record struct {
		// lobster-trace: R.field
		Field int
	}
)
// lobster-trace: R.method
func (r *Record) Run() {
	// lobster-exclude: body reason
}
`,
		"sub/source_test.go": `package sub
import t "testing"
// lobster-trace: R.test
func TestRun(t *t.T) {}
// lobster-trace: R.struct
type TestData struct {}
`,
		".hidden/bad.go":  "invalid Go",
		"_build/bad.go":   "invalid Go",
		"vendor/bad.go":   "invalid Go",
		"testdata/bad.go": "invalid Go",
		"nested/go.mod":   "module nested\n",
		"nested/bad.go":   "invalid Go",
	}
	for name, contents := range files {
		filename := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(filename), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := extract(root, "..")
	if err != nil {
		t.Fatal(err)
	}
	want := []source{
		{Item: item{Location: location{"file", "../sub/source.go", 5, 2}, Name: "example.com/project/sub:Record", Refs: []string{"req R.group", "req R.field"}, JustUp: []string{"specific reason"}, JustDown: []string{}, JustGlobal: []string{}, Kind: "Struct"}, Package: "example.com/project/sub"},
		{Item: item{Location: location{"file", "../sub/source.go", 11, 1}, Name: "example.com/project/sub:*Record.Run", Refs: []string{"req R.method"}, JustUp: []string{"body reason"}, JustDown: []string{}, JustGlobal: []string{}, Kind: "Function"}, Package: "example.com/project/sub"},
		{Item: item{Location: location{"file", "../sub/source_test.go", 4, 1}, Name: "example.com/project/sub:TestRun", Refs: []string{"req R.test"}, JustUp: []string{}, JustDown: []string{}, JustGlobal: []string{}, Kind: "Function"}, Package: "example.com/project/sub", Test: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sources:\n got: %#v\nwant: %#v", got, want)
	}
}

// TestExtractMergesDuplicateDeclarations verifies that declarations sharing an
// identity, such as build-constrained variants and init functions, are merged
// into a single item without duplicate annotations.
func TestExtractMergesDuplicateDeclarations(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module p\n",
		"a_linux.go": `//go:build linux

package p
// lobster-trace: R.one
func F() {}
// lobster-trace: R.init
func init() {}
// lobster-exclude: platform glue
func G() {}
`,
		"b_windows.go": `//go:build windows

package p
// lobster-trace: R.one R.two
func F() {}
// lobster-exclude: setup only
func init() {}
// lobster-exclude: platform glue
func G() {}
`,
	}
	for name, contents := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
	sources, err := extract(root, ".")
	if err != nil {
		t.Fatal(err)
	}
	code, _, _ := makeDocuments(sources, nil)
	want := []item{
		{Tag: "go p:F", Location: location{"file", "a_linux.go", 5, 1}, Name: "p:F", Refs: []string{"req R.one", "req R.two"}, JustUp: []string{}, JustDown: []string{}, JustGlobal: []string{}, Language: "Go", Kind: "Function"},
		{Tag: "go p:G", Location: location{"file", "a_linux.go", 9, 1}, Name: "p:G", Refs: []string{}, JustUp: []string{"platform glue"}, JustDown: []string{}, JustGlobal: []string{}, Language: "Go", Kind: "Function"},
		{Tag: "go p:init", Location: location{"file", "a_linux.go", 7, 1}, Name: "p:init", Refs: []string{"req R.init"}, JustUp: []string{"setup only"}, JustDown: []string{}, JustGlobal: []string{}, Language: "Go", Kind: "Function"},
	}
	if !reflect.DeepEqual(code.Data, want) {
		t.Fatalf("code items:\n got: %#v\nwant: %#v", code.Data, want)
	}
}

// TestReadModuleIgnoresComments verifies that comments in go.mod do not affect
// the module path.
func TestReadModuleIgnoresComments(t *testing.T) {
	root := t.TempDir()
	mod := "// Module header\nmodule example.com/p // trailing comment\n\ngo 1.22\n"
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte(mod), 0644); err != nil {
		t.Fatal(err)
	}
	module, err := readModule(root)
	if err != nil {
		t.Fatal(err)
	}
	if module != "example.com/p" {
		t.Fatalf("got module %q, want %q", module, "example.com/p")
	}
}

// TestResultStatusRequiresCompleteSuccessfulTest verifies that a test is only
// reported as "ok" if it, its subtests and its package completed successfully.
func TestResultStatusRequiresCompleteSuccessfulTest(t *testing.T) {
	tests := []struct {
		name string
		json string
		want string
	}{
		{"pass", `{"Action":"start","Package":"p"}
{"Action":"run","Package":"p","Test":"TestA"}
{"Action":"pass","Package":"p","Test":"TestA"}
{"Action":"pass","Package":"p"}`, "ok"},
		{"failed subtest", `{"Action":"start","Package":"p"}
{"Action":"run","Package":"p","Test":"TestA"}
{"Action":"run","Package":"p","Test":"TestA/sub"}
{"Action":"fail","Package":"p","Test":"TestA/sub"}
{"Action":"fail","Package":"p","Test":"TestA"}
{"Action":"fail","Package":"p"}`, "fail"},
		{"skipped subtest", `{"Action":"start","Package":"p"}
{"Action":"run","Package":"p","Test":"TestA"}
{"Action":"run","Package":"p","Test":"TestA/sub"}
{"Action":"skip","Package":"p","Test":"TestA/sub"}
{"Action":"pass","Package":"p","Test":"TestA"}
{"Action":"pass","Package":"p"}`, "not run"},
		{"incomplete", `{"Action":"run","Package":"p","Test":"TestA"}`, "not run"},
		{"pass without start", `{"Action":"pass","Package":"p","Test":"TestA"}`, "not run"},
		{"missing package result", `{"Action":"start","Package":"p"}
{"Action":"run","Package":"p","Test":"TestA"}
{"Action":"pass","Package":"p","Test":"TestA"}`, "not run"},
		{"incomplete subtest", `{"Action":"start","Package":"p"}
{"Action":"run","Package":"p","Test":"TestA"}
{"Action":"run","Package":"p","Test":"TestA/sub"}
{"Action":"pass","Package":"p","Test":"TestA"}
{"Action":"pass","Package":"p"}`, "not run"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			statuses := map[string]string{}
			if err := readResult(strings.NewReader(tc.json), statuses); err != nil {
				t.Fatal(err)
			}
			if statuses["p:TestA"] != tc.want {
				t.Fatalf("got %q, want %q", statuses["p:TestA"], tc.want)
			}
		})
	}
}

// TestRejectsNonTestAnnotationsInTestFiles verifies that annotated functions in
// test files that are not Test functions are rejected.
func TestRejectsNonTestAnnotationsInTestFiles(t *testing.T) {
	for _, fn := range []string{
		"func Testhelper(t *testing.T) {}",
		"func TestHelper(t int) {}",
		"func TestMain(t *testing.M) {}",
		"func TestHelper(t, u *testing.T) {}",
	} {
		t.Run(fn, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module p\n"), 0644); err != nil {
				t.Fatal(err)
			}
			file := "package p\nimport \"testing\"\n// lobster-trace: R.one\n" + fn
			if err := os.WriteFile(filepath.Join(root, "x_test.go"), []byte(file), 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := extract(root, "."); err == nil {
				t.Fatal("invalid test annotation was accepted")
			}
		})
	}
}

// TestRejectsEmptyAnnotationAfterValidAnnotation verifies that an empty
// annotation is rejected even if a valid one precedes it.
func TestRejectsEmptyAnnotationAfterValidAnnotation(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module p\n"), 0644); err != nil {
		t.Fatal(err)
	}
	source := "package p\n// lobster-trace: R.valid\n// lobster-trace:\nfunc F() {}\n"
	if err := os.WriteFile(filepath.Join(root, "source.go"), []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := extract(root, "."); err == nil {
		t.Fatal("empty annotation after a valid annotation was accepted")
	}
}

// TestResultsAcrossFilesKeepWorstStatus verifies that a failure in one result
// file is not masked by a pass in another, and that malformed input is rejected.
func TestResultsAcrossFilesKeepWorstStatus(t *testing.T) {
	statuses := map[string]string{}
	for _, data := range []string{
		`{"Action":"start","Package":"p"}
{"Action":"run","Package":"p","Test":"TestA"}
{"Action":"fail","Package":"p","Test":"TestA"}
{"Action":"fail","Package":"p"}`,
		`{"Action":"start","Package":"p"}
{"Action":"run","Package":"p","Test":"TestA"}
{"Action":"pass","Package":"p","Test":"TestA"}
{"Action":"pass","Package":"p"}`,
	} {
		if err := readResult(strings.NewReader(data), statuses); err != nil {
			t.Fatal(err)
		}
	}
	if statuses["p:TestA"] != "fail" {
		t.Fatalf("failure was masked: %v", statuses)
	}
	if err := readResult(strings.NewReader("not JSON"), statuses); err == nil {
		t.Fatal("malformed input was accepted")
	}
}
