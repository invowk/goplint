// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis"
)

func TestShouldSkipFunc(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		funcName string
		want     bool
	}{
		{name: "init", funcName: "init", want: true},
		{name: "main", funcName: "main", want: true},
		{name: "Test prefix", funcName: "TestFoo", want: false},
		{name: "Benchmark prefix", funcName: "BenchmarkFoo", want: false},
		{name: "Fuzz prefix", funcName: "FuzzFoo", want: false},
		{name: "Example prefix", funcName: "ExampleFoo", want: false},
		{name: "normal func", funcName: "doSomething", want: false},
		{name: "Testing (still Test prefix)", funcName: "Testing", want: false},
		{name: "test lowercase", funcName: "testHelper", want: false},
		{name: "Mainfunc (not main)", funcName: "Mainfunc", want: false},
		{name: "Init capitalized (not init)", funcName: "Init", want: false},
		{name: "empty name", funcName: "", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fn := &ast.FuncDecl{
				Name: ast.NewIdent(tt.funcName),
			}
			got := shouldSkipFunc(fn)
			if got != tt.want {
				t.Errorf("shouldSkipFunc(%q) = %v, want %v", tt.funcName, got, tt.want)
			}
		})
	}
}

func TestInterfaceContractMethodExemption(t *testing.T) {
	t.Parallel()

	src := `package fixture

type T struct{}

func (T) String() string            { return "" }
func (T) Error() string             { return "" }
func (T) GoString() string          { return "" }
func (T) MarshalText() ([]byte, error)   { return nil, nil }
func (T) MarshalBinary() ([]byte, error) { return nil, nil }
func (T) MarshalJSON() ([]byte, error)   { return nil, nil }

func (T) wrongString() int           { return 0 }
func (T) GetName() string            { return "" }
func String() string                 { return "" }
func Error() string                  { return "" }
`
	// Include negative overloaded names on separate receivers so each method has a unique signature on its type.
	src2 := `package fixture2

type Bad1 struct{}
func (Bad1) String() int { return 0 }
func (Bad1) Error() int  { return 0 }
func (Bad1) GoString() int { return 0 }
func (Bad1) MarshalText() (string, error) { return "", nil }
func (Bad1) MarshalBinary() (string, error) { return "", nil }
func (Bad1) MarshalJSON() ([]byte, string) { return nil, "" }

type Bad2 struct{}
func (Bad2) String(x int) string { return "" }
func (Bad2) Error() (string, error) { return "", nil }
func (Bad2) MarshalText() []byte { return nil }
func (Bad2) MarshalTextWrongErr() ([]byte, string) { return nil, "" }

type Bad3 struct{}
func (Bad3) Write(p ...byte) (int, error) { return 0, nil }
func (Bad3) Set(s ...string) error { return nil }
func (Bad3) UnmarshalJSON(p ...byte) error { return nil }
`

	checkDecls := func(t *testing.T, code string) (*analysis.Pass, map[string]*ast.FuncDecl) {
		t.Helper()
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "fixture.go", code, parser.ParseComments)
		if err != nil {
			t.Fatalf("ParseFile() error = %v", err)
		}
		info := &types.Info{
			Defs: make(map[*ast.Ident]types.Object),
		}
		conf := types.Config{}
		pkg, err := conf.Check("example.com/fixture", fset, []*ast.File{file}, info)
		if err != nil {
			t.Fatalf("types.Config.Check() error = %v", err)
		}
		pass := &analysis.Pass{
			Fset:      fset,
			Files:     []*ast.File{file},
			Pkg:       pkg,
			TypesInfo: info,
		}
		decls := make(map[string]*ast.FuncDecl)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			key := fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) > 0 {
				if id, ok := fn.Recv.List[0].Type.(*ast.Ident); ok {
					key = id.Name + "." + fn.Name.Name
				}
			}
			decls[key] = fn
		}
		return pass, decls
	}

	pass1, decls1 := checkDecls(t, src)
	pass2, decls2 := checkDecls(t, src2)

	tests := []struct {
		name string
		pass *analysis.Pass
		fn   *ast.FuncDecl
		want bool
	}{
		{name: "T.String() string", pass: pass1, fn: decls1["T.String"], want: true},
		{name: "T.Error() string", pass: pass1, fn: decls1["T.Error"], want: true},
		{name: "T.GoString() string", pass: pass1, fn: decls1["T.GoString"], want: true},
		{name: "T.MarshalText() ([]byte, error)", pass: pass1, fn: decls1["T.MarshalText"], want: true},
		{name: "T.MarshalBinary() ([]byte, error)", pass: pass1, fn: decls1["T.MarshalBinary"], want: true},
		{name: "T.MarshalJSON() ([]byte, error)", pass: pass1, fn: decls1["T.MarshalJSON"], want: true},
		{name: "T.GetName() string", pass: pass1, fn: decls1["T.GetName"], want: false},
		{name: "String without receiver", pass: pass1, fn: decls1["String"], want: false},
		{name: "Error without receiver", pass: pass1, fn: decls1["Error"], want: false},
		{name: "Bad1.String() int", pass: pass2, fn: decls2["Bad1.String"], want: false},
		{name: "Bad1.Error() int", pass: pass2, fn: decls2["Bad1.Error"], want: false},
		{name: "Bad1.GoString() int", pass: pass2, fn: decls2["Bad1.GoString"], want: false},
		{name: "Bad1.MarshalText() (string, error)", pass: pass2, fn: decls2["Bad1.MarshalText"], want: false},
		{name: "Bad1.MarshalBinary() (string, error)", pass: pass2, fn: decls2["Bad1.MarshalBinary"], want: false},
		{name: "Bad1.MarshalJSON() ([]byte, string)", pass: pass2, fn: decls2["Bad1.MarshalJSON"], want: false},
		{name: "Bad2.String(x int) string", pass: pass2, fn: decls2["Bad2.String"], want: false},
		{name: "Bad2.Error() (string, error)", pass: pass2, fn: decls2["Bad2.Error"], want: false},
		{name: "Bad2.MarshalText() []byte", pass: pass2, fn: decls2["Bad2.MarshalText"], want: false},
		{name: "Bad3.Write(p ...byte) variadic", pass: pass2, fn: decls2["Bad3.Write"], want: false},
		{name: "Bad3.Set(s ...string) variadic", pass: pass2, fn: decls2["Bad3.Set"], want: false},
		{name: "Bad3.UnmarshalJSON(p ...byte) variadic", pass: pass2, fn: decls2["Bad3.UnmarshalJSON"], want: false},
		{name: "nil pass", pass: nil, fn: decls1["T.String"], want: false},
		{name: "nil FuncDecl", pass: pass1, fn: nil, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := isKnownInterfaceContractMethod(tt.pass, tt.fn); got != tt.want {
				t.Errorf("isKnownInterfaceContractMethod() = %v, want %v", got, tt.want)
			}
		})
	}

	if matchesInterfaceContractSignature("String", nil) {
		t.Error("matchesInterfaceContractSignature(nil) = true, want false")
	}
}

func TestParseDirectiveKeys(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		text        string
		wantKeys    []string
		wantUnknown []string
	}{
		{
			name:     "plint:ignore standalone",
			text:     "//plint:ignore",
			wantKeys: []string{"ignore"},
		},
		{
			name:     "plint:internal standalone",
			text:     "//plint:internal",
			wantKeys: []string{"internal"},
		},
		{
			name:     "combined ignore,internal",
			text:     "//plint:ignore,internal",
			wantKeys: []string{"ignore", "internal"},
		},
		{
			name:     "combined internal,ignore (order preserved)",
			text:     "//plint:internal,ignore",
			wantKeys: []string{"internal", "ignore"},
		},
		{
			name:     "combined with reason suffix",
			text:     "//plint:ignore,internal -- computed cache",
			wantKeys: []string{"ignore", "internal"},
		},
		{
			name:     "goplint prefix combined",
			text:     "//goplint:ignore,internal",
			wantKeys: []string{"ignore", "internal"},
		},
		{
			name:     "whitespace around comma trimmed",
			text:     "//plint:ignore, internal",
			wantKeys: []string{"ignore", "internal"},
		},
		{
			name:        "known and unknown keys mixed",
			text:        "//plint:ignore,foo",
			wantKeys:    []string{"ignore"},
			wantUnknown: []string{"foo"},
		},
		{
			name:        "all unknown keys",
			text:        "//plint:foo,bar",
			wantUnknown: []string{"foo", "bar"},
		},
		{
			name:     "nolint:goplint special case",
			text:     "//nolint:goplint",
			wantKeys: []string{"ignore"},
		},
		{
			name: "nolint near-miss does not match",
			text: "//nolint:goplintfoo",
		},
		{
			name:     "nolint list matches goplint exactly",
			text:     "//nolint:unused,goplint",
			wantKeys: []string{"ignore"},
		},
		{
			name: "regular comment, no directive prefix",
			text: "// regular comment",
		},
		{
			name: "empty string",
			text: "",
		},
		{
			name:     "plint:ignore with space after //",
			text:     "// plint:ignore",
			wantKeys: []string{"ignore"},
		},
		{
			name:     "goplint:ignore with reason",
			text:     "//goplint:ignore -- display label",
			wantKeys: []string{"ignore"},
		},
		{
			name:        "trailing comma produces empty token (ignored)",
			text:        "//plint:ignore,",
			wantKeys:    []string{"ignore"},
			wantUnknown: nil,
		},
		{
			name:     "plint:render standalone",
			text:     "//plint:render",
			wantKeys: []string{"render"},
		},
		{
			name:     "combined render,internal",
			text:     "//plint:render,internal",
			wantKeys: []string{"render", "internal"},
		},
		{
			name:     "combined ignore,render",
			text:     "//plint:ignore,render",
			wantKeys: []string{"ignore", "render"},
		},
		// Prose references must NOT trigger directives.
		{
			name: "prose reference to plint:ignore",
			text: "// see plint:ignore for docs",
		},
		{
			name: "prose reference to goplint:ignore",
			text: "// refer to goplint:ignore directive",
		},
		{
			name: "prose reference to nolint:goplint",
			text: "// see nolint:goplint convention",
		},
		{
			name: "prose mid-sentence plint:render",
			text: "// use plint:render for display functions",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			gotKeys, gotUnknown := parseDirectiveKeys(tt.text)
			if !slices.Equal(gotKeys, tt.wantKeys) {
				t.Errorf("parseDirectiveKeys(%q) keys = %v, want %v", tt.text, gotKeys, tt.wantKeys)
			}
			if !slices.Equal(gotUnknown, tt.wantUnknown) {
				t.Errorf("parseDirectiveKeys(%q) unknown = %v, want %v", tt.text, gotUnknown, tt.wantUnknown)
			}
		})
	}
}

func TestHasIgnoreDirective(t *testing.T) {
	t.Parallel()

	makeCommentGroup := func(text string) *ast.CommentGroup {
		if text == "" {
			return nil
		}
		return &ast.CommentGroup{
			List: []*ast.Comment{{Text: text}},
		}
	}

	tests := []struct {
		name        string
		doc         string
		lineComment string
		want        bool
	}{
		{
			name:        "goplint:ignore in line comment",
			lineComment: "//goplint:ignore",
			want:        true,
		},
		{
			name:        "nolint:goplint in line comment",
			lineComment: "//nolint:goplint",
			want:        true,
		},
		{
			name:        "nolint near-miss does not suppress",
			lineComment: "//nolint:goplintfoo",
			want:        false,
		},
		{
			name: "goplint:ignore in doc comment",
			doc:  "//goplint:ignore -- reason",
			want: true,
		},
		{
			name:        "regular comment, no directive",
			lineComment: "// regular comment",
			want:        false,
		},
		{
			name: "both nil",
			want: false,
		},
		{
			name:        "directive with extra text",
			lineComment: "//goplint:ignore -- display label",
			want:        true,
		},
		{
			name:        "directive in doc, regular in line",
			doc:         "//goplint:ignore",
			lineComment: "// something else",
			want:        true,
		},
		{
			name:        "plint:ignore short-form alias",
			lineComment: "//plint:ignore -- short form",
			want:        true,
		},
		{
			name: "plint:ignore in doc comment",
			doc:  "//plint:ignore",
			want: true,
		},
		{
			name:        "combined ignore,internal matches ignore",
			lineComment: "//plint:ignore,internal",
			want:        true,
		},
		{
			name:        "combined internal,ignore matches ignore",
			lineComment: "//plint:internal,ignore",
			want:        true,
		},
		{
			name:        "goplint combined matches ignore",
			lineComment: "//goplint:ignore,internal",
			want:        true,
		},
		// Prose references must not suppress findings.
		{
			name:        "prose reference to plint:ignore in line comment",
			lineComment: "// see plint:ignore for docs",
			want:        false,
		},
		{
			name: "prose reference to goplint:ignore in doc comment",
			doc:  "// refer to goplint:ignore directive",
			want: false,
		},
		{
			name:        "prose reference to nolint:goplint",
			lineComment: "// see nolint:goplint convention",
			want:        false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			doc := makeCommentGroup(tt.doc)
			lineComment := makeCommentGroup(tt.lineComment)
			got := hasIgnoreDirective(doc, lineComment)
			if got != tt.want {
				t.Errorf("hasIgnoreDirective(doc=%q, line=%q) = %v, want %v",
					tt.doc, tt.lineComment, got, tt.want)
			}
		})
	}
}

func TestHasInternalDirective(t *testing.T) {
	t.Parallel()

	makeCommentGroup := func(text string) *ast.CommentGroup {
		if text == "" {
			return nil
		}
		return &ast.CommentGroup{
			List: []*ast.Comment{{Text: text}},
		}
	}

	tests := []struct {
		name        string
		doc         string
		lineComment string
		want        bool
	}{
		{
			name:        "plint:internal in line comment",
			lineComment: "//plint:internal",
			want:        true,
		},
		{
			name: "plint:internal in doc comment",
			doc:  "//plint:internal -- computed cache",
			want: true,
		},
		{
			name:        "plint:ignore does not match internal",
			lineComment: "//plint:ignore",
			want:        false,
		},
		{
			name:        "regular comment",
			lineComment: "// some comment",
			want:        false,
		},
		{
			name: "both nil",
			want: false,
		},
		{
			name:        "combined ignore,internal matches internal",
			lineComment: "//plint:ignore,internal",
			want:        true,
		},
		{
			name:        "combined internal,ignore matches internal",
			lineComment: "//plint:internal,ignore",
			want:        true,
		},
		{
			name:        "combined with reason matches internal",
			lineComment: "//plint:ignore,internal -- cache",
			want:        true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			doc := makeCommentGroup(tt.doc)
			lineComment := makeCommentGroup(tt.lineComment)
			got := hasInternalDirective(doc, lineComment)
			if got != tt.want {
				t.Errorf("hasInternalDirective(doc=%q, line=%q) = %v, want %v",
					tt.doc, tt.lineComment, got, tt.want)
			}
		})
	}
}

func TestHasRenderDirective(t *testing.T) {
	t.Parallel()

	makeCommentGroup := func(text string) *ast.CommentGroup {
		if text == "" {
			return nil
		}
		return &ast.CommentGroup{
			List: []*ast.Comment{{Text: text}},
		}
	}

	tests := []struct {
		name        string
		doc         string
		lineComment string
		want        bool
	}{
		{
			name: "plint:render in doc comment",
			doc:  "//plint:render",
			want: true,
		},
		{
			name:        "plint:render in line comment",
			lineComment: "//plint:render -- display text",
			want:        true,
		},
		{
			name:        "combined render,internal",
			lineComment: "//plint:render,internal",
			want:        true,
		},
		{
			name:        "combined ignore,render",
			lineComment: "//plint:ignore,render",
			want:        true,
		},
		{
			name:        "plint:ignore does not match render",
			lineComment: "//plint:ignore",
			want:        false,
		},
		{
			name:        "plint:internal does not match render",
			lineComment: "//plint:internal",
			want:        false,
		},
		{
			name:        "regular comment",
			lineComment: "// render this text",
			want:        false,
		},
		{
			name: "both nil",
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			doc := makeCommentGroup(tt.doc)
			lineComment := makeCommentGroup(tt.lineComment)
			got := hasRenderDirective(doc, lineComment)
			if got != tt.want {
				t.Errorf("hasRenderDirective(doc=%q, line=%q) = %v, want %v",
					tt.doc, tt.lineComment, got, tt.want)
			}
		})
	}
}

func TestReceiverTypeName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		expr ast.Expr
		want string
	}{
		{
			name: "simple ident",
			expr: &ast.Ident{Name: "MyType"},
			want: "MyType",
		},
		{
			name: "pointer receiver",
			expr: &ast.StarExpr{X: &ast.Ident{Name: "MyType"}},
			want: "MyType",
		},
		{
			name: "generic single param T[P]",
			expr: &ast.IndexExpr{X: &ast.Ident{Name: "Container"}},
			want: "Container",
		},
		{
			name: "generic multi param T[P1, P2]",
			expr: &ast.IndexListExpr{X: &ast.Ident{Name: "Pair"}},
			want: "Pair",
		},
		{
			name: "star with non-ident inner",
			expr: &ast.StarExpr{X: &ast.SelectorExpr{
				X:   &ast.Ident{Name: "pkg"},
				Sel: &ast.Ident{Name: "Type"},
			}},
			want: "",
		},
		{
			name: "index with non-ident inner",
			expr: &ast.IndexExpr{X: &ast.SelectorExpr{
				X:   &ast.Ident{Name: "pkg"},
				Sel: &ast.Ident{Name: "Type"},
			}},
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := receiverTypeName(tt.expr)
			if got != tt.want {
				t.Errorf("receiverTypeName() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPackageName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		pkg  *types.Package
		want string
	}{
		{
			name: "multi-segment path",
			pkg:  types.NewPackage("github.com/foo/bar", "bar"),
			want: "bar",
		},
		{
			name: "single segment",
			pkg:  types.NewPackage("mypackage", "mypackage"),
			want: "mypackage",
		},
		{
			name: "nil package",
			pkg:  nil,
			want: "",
		},
		{
			name: "deep nesting",
			pkg:  types.NewPackage("github.com/org/repo/internal/deep/pkg", "pkg"),
			want: "pkg",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := packageName(tt.pkg)
			if got != tt.want {
				t.Errorf("packageName(%v) = %q, want %q", tt.pkg, got, tt.want)
			}
		})
	}
}

// TestIsTestFile verifies _test.go detection by calling the real
// isTestFile function with a minimal analysis.Pass (only Fset populated).
func TestIsTestFile(t *testing.T) {
	t.Parallel()

	fset := token.NewFileSet()

	testFile := fset.AddFile("foo_test.go", -1, 100)
	testPos := testFile.Pos(0)

	regularFile := fset.AddFile("foo.go", -1, 100)
	regularPos := regularFile.Pos(0)

	// Minimal-named test file — exactly 8 chars ("_test.go").
	minimalTestFile := fset.AddFile("_test.go", -1, 100)
	minimalTestPos := minimalTestFile.Pos(0)

	// analysis.Pass is a struct, so we can construct a partial instance
	// with only the Fset field populated — isTestFile only uses pass.Fset.
	pass := &analysis.Pass{Fset: fset}

	if !isTestFile(pass, testPos) {
		t.Error("expected foo_test.go to be detected as test file")
	}
	if isTestFile(pass, regularPos) {
		t.Error("expected foo.go to NOT be detected as test file")
	}
	if !isTestFile(pass, minimalTestPos) {
		t.Error("expected _test.go (minimal name) to be detected as test file")
	}
}

func TestHasIgnoreAtPos_StatementOwnership(t *testing.T) {
	t.Parallel()

	parse := func(t *testing.T, src string) (*analysis.Pass, *ast.BlockStmt) {
		t.Helper()
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "test.go", src, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse error: %v", err)
		}

		var body *ast.BlockStmt
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "f" {
				continue
			}
			body = fn.Body
			break
		}
		if body == nil {
			t.Fatal("function f not found")
		}

		pass := &analysis.Pass{
			Fset:  fset,
			Files: []*ast.File{file},
		}
		return pass, body
	}

	t.Run("standalone previous-line directive suppresses", func(t *testing.T) {
		t.Parallel()
		src := `package p
func f() {
	//goplint:ignore
	x := 1
	_ = x
}`
		pass, body := parse(t, src)
		assign, ok := body.List[0].(*ast.AssignStmt)
		if !ok {
			t.Fatalf("expected AssignStmt, got %T", body.List[0])
		}
		if !hasIgnoreAtPos(pass, assign.Pos()) {
			t.Fatal("expected previous-line standalone directive to suppress statement")
		}
	})

	t.Run("trailing previous-line directive does not suppress next statement", func(t *testing.T) {
		t.Parallel()
		src := `package p
func f() {
	x := 1 //goplint:ignore
	y := 2
	_ = x
	_ = y
}`
		pass, body := parse(t, src)
		assign, ok := body.List[1].(*ast.AssignStmt)
		if !ok {
			t.Fatalf("expected AssignStmt, got %T", body.List[1])
		}
		if hasIgnoreAtPos(pass, assign.Pos()) {
			t.Fatal("expected trailing comment on previous statement to not suppress next statement")
		}
	})
}
