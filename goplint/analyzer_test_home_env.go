// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"
)

func inspectTestHomeEnvPlatform(
	pass *analysis.Pass,
	fn *ast.FuncDecl,
	cfg *ExceptionConfig,
	bl *BaselineConfig,
) {
	if fn == nil || fn.Body == nil || shouldSkipFunc(fn) {
		return
	}
	if !isTestFile(pass, fn.Pos()) {
		return
	}
	if hasIgnoreDirective(fn.Doc, nil) || hasNonWindowsBuildTag(pass, fn.Pos()) || functionSetsUserProfileEnv(pass, fn.Body) {
		return
	}

	funcQualName := qualFuncName(pass, fn)
	if isPlatformCategoryExcepted(cfg, funcQualName+".test-home-env-platform", CategoryTestHomeEnvPlatform) {
		return
	}

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if !isDirectHomeEnvSetter(pass, call) || hasIgnoreAtPos(pass, call.Pos()) {
			return true
		}
		reportTestHomeEnvPlatform(pass, call, funcQualName, bl)
		return true
	})
}

func isDirectHomeEnvSetter(pass *analysis.Pass, call *ast.CallExpr) bool {
	if len(call.Args) < 2 {
		return false
	}
	if isTestingSetenvHomeCall(pass, call) {
		return true
	}
	if isPackageFuncMatch(pass, call, "os", func(name string) bool { return name == "Setenv" }) {
		return isStringConstant(pass, call.Args[0], "HOME")
	}
	if !isPackageFuncMatch(pass, call, "github.com/invowk/invowk/internal/testutil", func(name string) bool {
		return name == "MustSetenv"
	}) {
		return false
	}
	return len(call.Args) >= 3 && isStringConstant(pass, call.Args[1], "HOME")
}

func isTestingSetenvHomeCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	if !isStringConstant(pass, call.Args[0], "HOME") {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel == nil || sel.Sel.Name != "Setenv" {
		return false
	}
	receiverType := pass.TypesInfo.TypeOf(sel.X)
	return isTestingHomeSetterReceiver(receiverType)
}

func isTestingHomeSetterReceiver(receiverType types.Type) bool {
	if receiverType == nil {
		return false
	}
	t := types.Unalias(receiverType)
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	named, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	if obj == nil || obj.Pkg() == nil || obj.Pkg().Path() != "testing" {
		return false
	}
	switch obj.Name() {
	case "T", "B", "F", "TB":
		return true
	default:
		return false
	}
}

func reportTestHomeEnvPlatform(pass *analysis.Pass, call *ast.CallExpr, funcQualName string, bl *BaselineConfig) {
	msg := fmt.Sprintf(
		"test %s sets HOME directly; use internal/testutil.SetHomeDir(t, dir) so os.UserHomeDir sees USERPROFILE on Windows",
		funcQualName,
	)
	findingID := PackageScopedFindingID(pass, CategoryTestHomeEnvPlatform, funcQualName, semanticNodeKey(pass, call.Pos()))
	reportFindingIfNotBaselined(pass, bl, call.Pos(), CategoryTestHomeEnvPlatform, findingID, msg)
}

var nonWindowsOSTags = map[string]bool{
	"aix": true, "android": true, "darwin": true, "dragonfly": true,
	"freebsd": true, "hurd": true, "illumos": true, "ios": true,
	"js": true, "linux": true, "nacl": true, "netbsd": true,
	"openbsd": true, "plan9": true, "solaris": true, "unix": true,
	"wasip1": true, "zos": true,
}

func hasNonWindowsBuildTag(pass *analysis.Pass, pos token.Pos) bool {
	if pass == nil || pass.Fset == nil {
		return false
	}
	targetFile := pass.Fset.Position(pos).Filename
	for _, file := range pass.Files {
		if file == nil || pass.Fset.Position(file.Pos()).Filename != targetFile {
			continue
		}
		for _, cg := range file.Comments {
			if cg == nil || cg.Pos() >= file.Package {
				continue
			}
			for _, c := range cg.List {
				if !constraint.IsGoBuild(c.Text) && !constraint.IsPlusBuild(c.Text) {
					continue
				}
				expr, err := constraint.Parse(c.Text)
				if err != nil {
					continue
				}
				if constraintExcludesWindows(expr) {
					return true
				}
			}
		}
	}
	return false
}

func constraintExcludesWindows(expr constraint.Expr) bool {
	switch e := expr.(type) {
	case *constraint.TagExpr:
		return nonWindowsOSTags[e.Tag]
	case *constraint.NotExpr:
		tag, ok := e.X.(*constraint.TagExpr)
		return ok && tag.Tag == "windows"
	case *constraint.AndExpr:
		return constraintExcludesWindows(e.X) || constraintExcludesWindows(e.Y)
	case *constraint.OrExpr:
		return constraintExcludesWindows(e.X) && constraintExcludesWindows(e.Y)
	default:
		return false
	}
}

func functionSetsUserProfileEnv(pass *analysis.Pass, body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) < 2 {
			return true
		}
		if isTestingSetenvKey(pass, call, "USERPROFILE") ||
			(isPackageFuncMatch(pass, call, "os", func(name string) bool { return name == "Setenv" }) && isStringConstant(pass, call.Args[0], "USERPROFILE")) ||
			(isPackageFuncMatch(pass, call, "github.com/invowk/invowk/internal/testutil", func(name string) bool { return name == "MustSetenv" }) && len(call.Args) >= 3 && isStringConstant(pass, call.Args[1], "USERPROFILE")) {
			found = true
			return false
		}
		return true
	})
	return found
}

func isTestingSetenvKey(pass *analysis.Pass, call *ast.CallExpr, key string) bool {
	if !isStringConstant(pass, call.Args[0], key) {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel == nil || sel.Sel.Name != "Setenv" {
		return false
	}
	return isTestingHomeSetterReceiver(pass.TypesInfo.TypeOf(sel.X))
}
