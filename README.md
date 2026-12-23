# lobster-go

This command extracts explicit links from Go functions and tests into
[BMW's LOBSTER](https://github.com/bmw-software-engineering/lobster) interchange files. It has no third-party Go dependencies.

## Installation

Install it with Go 1.22 or later:

```sh
go install github.com/NewTec-GmbH/lobster-go@v0.1.0
```

Replace `v0.1.0` with the desired published version. Ensure Go's binary directory
(`GOBIN`, or `GOPATH/bin` when `GOBIN` is unset) is on your `PATH`.

To build and test from a checkout:

```sh
go test ./...
go build -o lobster-go .
```

## Usage

Add a trace comment directly above a function or method, or inside its body:

```go
// lobster-trace: SweReqs.example_requirement
func implement() {}
```

Structs can be traced by annotating a struct declaration. Other type
declarations, such as interfaces, are not extracted:

```go
// lobster-trace: SweReqs.example_requirement
type Example struct {}
```

In a `_test.go` file, annotate a top-level `Test...` function in the same way.
Structs in `_test.go` files are test fixtures and are ignored.
Separate multiple requirement names with spaces. References are emitted in the
LOBSTER `req` namespace. Only annotated functions, methods, structs, and tests
are extracted; helper functions and unannotated tests are not evidence.

Use `lobster-exclude:` to add an implementation justification to a traced item:

```go
// lobster-exclude: No requirement covers this helper behavior.
func implement() {}
```

From the root of the Go module to analyze:

```sh
go test -count=1 -json ./... > test-results.json
lobster-go -root . -out trace-output -source-prefix . -results test-results.json
```

`-root` is the module root to scan, `-out` is the output directory, and
`-source-prefix` is the path from the report configuration to the module root.
Adjust the prefix when the report configuration is in a different directory.

`-results` may be repeated for separate runs; omit it to mark all tests as not
run. A test passes only if its test and package events are complete and none of
its subtests were skipped or failed. Failures and skips are retained across
supplied result files. Malformed or missing result files are errors. Input must
be the JSON event stream from `go test -json` or `gotestsum --jsonfile`, not
JUnit XML. Generate it from the same source revision as the extractor input;
the tool cannot authenticate the age or origin of a supplied event file.

The output consists of `go-code-lobster.json` and `go-test-lobster.json`. Each test is a single item located at its test function
that references its annotated requirements and carries its result. Status is
`ok`, `fail`, or `not run`.

The scanner reads all Go files under the root, including files excluded by build
tags, but skips hidden and underscore-prefixed directories, `vendor`, `testdata`,
and nested Go modules. It does not follow symlinked directories. Thus an annotated
test excluded from a run remains visible and has no passing result. Only top-level
test functions are supported; subtest results contribute to their enclosing test's
status.

Declarations that share an identity, such as platform-specific variants of a
function selected by build tags or multiple `init` functions in one package,
are merged into a single item. The item is located at the first declaration
found and carries the combined references and justifications of all of them.

## License

This project is distributed under GPL-3.0-or-later. See [LICENSE](LICENSE).

## Contribution

Unless you explicitly state otherwise, any contribution intentionally submitted for inclusion in the work by you, shall be licensed as above, without any additional terms or conditions.
