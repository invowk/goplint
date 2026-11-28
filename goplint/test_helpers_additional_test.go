// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"testing"

	"golang.org/x/tools/go/analysis"
)

func buildTypedPassFromSource(t testing.TB, src string) (*analysis.Pass, *ast.File) {
	t.Helper()
	pass, file, err := buildTypedPassFromSourceErr(src)
	if err != nil {
		t.Fatal(err)
	}
	return pass, file
}

func buildTypedPassFromSourceErr(src string) (*analysis.Pass, *ast.File, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "test.go", src, parser.ParseComments)
	if err != nil {
		return nil, nil, fmt.Errorf("parse error: %w", err)
	}

	info := &types.Info{
		Types:      make(map[ast.Expr]types.TypeAndValue),
		Defs:       make(map[*ast.Ident]types.Object),
		Uses:       make(map[*ast.Ident]types.Object),
		Selections: make(map[*ast.SelectorExpr]*types.Selection),
		Instances:  make(map[*ast.Ident]types.Instance),
	}

	cfg := &types.Config{Importer: importer.Default()}
	pkg, err := cfg.Check("testpkg", fset, []*ast.File{file}, info)
	if err != nil {
		return nil, nil, fmt.Errorf("type-check error: %w", err)
	}

	pass := &analysis.Pass{
		Fset:      fset,
		Files:     []*ast.File{file},
		Pkg:       pkg,
		TypesInfo: info,
	}
	return pass, file, nil
}

func findFuncDecl(t testing.TB, file *ast.File, name string) *ast.FuncDecl {
	t.Helper()
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		if fn.Name.Name == name {
			return fn
		}
	}
	t.Fatalf("function %q not found", name)
	return nil
}
