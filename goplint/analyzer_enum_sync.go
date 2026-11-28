// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"cuelang.org/go/cue"
	cueast "cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	cueformat "cuelang.org/go/cue/format"
	cueparser "cuelang.org/go/cue/parser"
	"golang.org/x/tools/go/analysis"
)

// enumCueAnnotation records a type declaration annotated with
// //goplint:enum-cue=<cuePath>. The analyzer compares the CUE
// disjunction members against the Go Validate() switch case literals.
type enumCueAnnotation struct {
	typeName         string         // unqualified Go type name (e.g., "RuntimeMode")
	cuePath          string         // CUE path expression (e.g., "#RuntimeType")
	pos              token.Pos      // position of the type declaration for diagnostics
	validateBody     *ast.BlockStmt // body of the Validate() method; nil if not found
	validateReceiver string         // receiver identifier used in Validate() (e.g., "m")
}

// inspectEnumSync compares Go Validate() switch case literals against CUE
// schema disjunction members for all types annotated with
// //goplint:enum-cue=<cuePath>. Reports missing-go and extra-go mismatches.
//
// CUE schema files are discovered by searching the package directory for
// files matching *_schema.cue. If no schema file is found, diagnostics are
// emitted on annotated types so developers know the check could not run.
func inspectEnumSync(pass *analysis.Pass, cfg *ExceptionConfig, bl *BaselineConfig) {
	annotations := collectEnumCueAnnotations(pass, cfg)
	if len(annotations) == 0 {
		return
	}

	schemaBytes, schemaFilename, err := findPackageCUESchema(pass)
	if err != nil || schemaBytes == nil {
		pkgName := packageName(pass.Pkg)
		for _, ann := range annotations {
			qualName := pkgName + "." + ann.typeName
			excKey := qualName + ".no-schema.enum-cue-missing-go"
			if cfg.isExcepted(excKey) {
				continue
			}
			msg := fmt.Sprintf(
				"type %s has //goplint:enum-cue directive but no *_schema.cue file found in package directory",
				qualName)
			findingID := PackageScopedFindingID(pass, CategoryEnumCueMissingGo, qualName, "no-schema")
			if bl.ContainsFinding(CategoryEnumCueMissingGo, findingID, msg) {
				continue
			}
			reportDiagnostic(pass, ann.pos, CategoryEnumCueMissingGo, findingID, msg)
		}
		return
	}

	pkgName := packageName(pass.Pkg)

	for _, ann := range annotations {
		qualName := pkgName + "." + ann.typeName

		// Extract Go switch case literals from the Validate() body.
		var goCases []string
		if ann.validateBody != nil {
			goCases = extractSwitchCaseLiterals(pass, ann.validateBody, ann.validateReceiver)
		}
		goSet := make(map[string]bool, len(goCases))
		for _, v := range goCases {
			goSet[v] = true
		}

		// Extract CUE disjunction members from the schema.
		cueMembers, cueErr := extractCUEDisjunctionMembers(schemaBytes, schemaFilename, ann.cuePath)
		if cueErr != nil {
			excKey := qualName + ".cue-error.enum-cue-missing-go"
			if cfg.isExcepted(excKey) {
				continue
			}
			msg := fmt.Sprintf(
				"type %s: failed to extract CUE disjunction from %s at path %q: %v",
				qualName, filepath.Base(schemaFilename), ann.cuePath, cueErr)
			findingID := PackageScopedFindingID(pass, CategoryEnumCueMissingGo, qualName, ann.cuePath, "cue-error")
			if bl.ContainsFinding(CategoryEnumCueMissingGo, findingID, msg) {
				continue
			}
			reportDiagnostic(pass, ann.pos, CategoryEnumCueMissingGo, findingID, msg)
			continue
		}
		cueSet := make(map[string]bool, len(cueMembers))
		for _, v := range cueMembers {
			cueSet[v] = true
		}

		// Report CUE members absent from Go switch.
		for _, cueMember := range sortedKeys(cueSet) {
			if goSet[cueMember] {
				continue
			}
			excKey := fmt.Sprintf("%s.%s.enum-cue-missing-go", qualName, sanitizeForPattern(cueMember))
			if cfg.isExcepted(excKey) {
				continue
			}
			msg := fmt.Sprintf(
				"type %s: CUE member %q (at %s) is missing from Validate() switch cases",
				qualName, cueMember, ann.cuePath)
			findingID := PackageScopedFindingID(pass, CategoryEnumCueMissingGo, qualName, ann.cuePath, cueMember)
			if bl.ContainsFinding(CategoryEnumCueMissingGo, findingID, msg) {
				continue
			}
			reportDiagnostic(pass, ann.pos, CategoryEnumCueMissingGo, findingID, msg)
		}

		// Report Go switch cases absent from CUE disjunction.
		for _, goCase := range sortedKeys(goSet) {
			if cueSet[goCase] {
				continue
			}
			excKey := fmt.Sprintf("%s.%s.enum-cue-extra-go", qualName, sanitizeForPattern(goCase))
			if cfg.isExcepted(excKey) {
				continue
			}
			msg := fmt.Sprintf(
				"type %s: Validate() switch case %q is not present in CUE disjunction at %s",
				qualName, goCase, ann.cuePath)
			findingID := PackageScopedFindingID(pass, CategoryEnumCueExtraGo, qualName, ann.cuePath, goCase)
			if bl.ContainsFinding(CategoryEnumCueExtraGo, findingID, msg) {
				continue
			}
			reportDiagnostic(pass, ann.pos, CategoryEnumCueExtraGo, findingID, msg)
		}
	}
}

// collectEnumCueAnnotations scans all non-test files for type declarations
// annotated with //goplint:enum-cue=<cuePath>. For each annotated type,
// it also searches the package for the corresponding Validate() method body.
func collectEnumCueAnnotations(pass *analysis.Pass, cfg *ExceptionConfig) []enumCueAnnotation {
	var result []enumCueAnnotation

	for _, file := range pass.Files {
		filePath := pass.Fset.Position(file.Pos()).Filename
		if isTestFile(pass, file.Pos()) || cfg.isExcludedPath(filePath) {
			continue
		}
		for _, decl := range file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || ts.Assign.IsValid() {
					continue
				}
				cuePath, found := directiveValue(
					[]*ast.CommentGroup{gd.Doc, ts.Doc, ts.Comment}, "enum-cue")
				if !found || cuePath == "" {
					continue
				}
				validateBody, validateReceiver := findMethodBody(pass, ts.Name.Name, "Validate")
				result = append(result, enumCueAnnotation{
					typeName:         ts.Name.Name,
					cuePath:          cuePath,
					pos:              ts.Name.Pos(),
					validateBody:     validateBody,
					validateReceiver: validateReceiver,
				})
			}
		}
	}
	return result
}

// extractSwitchCaseLiterals walks a function body and collects string/int
// literals from switch case clauses. When receiverName is non-empty, only
// switches whose tag directly references the receiver (switch r { ... }) or
// a simple conversion of it (switch string(r) { ... }) are considered.
func extractSwitchCaseLiterals(pass *analysis.Pass, body *ast.BlockStmt, receiverName string) []string {
	var literals []string
	seen := make(map[string]bool)

	ast.Inspect(body, func(n ast.Node) bool {
		sw, ok := n.(*ast.SwitchStmt)
		if !ok {
			return true
		}
		if receiverName != "" && !switchTagUsesReceiver(pass, sw.Tag, receiverName) {
			return true
		}
		for _, stmt := range sw.Body.List {
			cc, ok := stmt.(*ast.CaseClause)
			if !ok || cc.List == nil || caseBodyAlwaysReturnsError(pass, cc.Body) {
				continue
			}
			for _, expr := range cc.List {
				lit, found := extractLiteralString(expr)
				if !found {
					// Try resolving named constant identifiers
					// (e.g., case RuntimeNative: where RuntimeNative = "native").
					lit, found = resolveConstantValueOK(pass, expr)
				}
				if found && !seen[lit] {
					seen[lit] = true
					literals = append(literals, lit)
				}
			}
		}
		return true
	})
	return literals
}

func caseBodyAlwaysReturnsError(pass *analysis.Pass, stmts []ast.Stmt) bool {
	if len(stmts) == 0 {
		return false
	}
	lastStmt, isReturn := stmts[len(stmts)-1].(*ast.ReturnStmt)
	if !isReturn || len(lastStmt.Results) == 0 {
		return false
	}
	lastResult := lastStmt.Results[len(lastStmt.Results)-1]
	if !isDefinitiveErrorConstructorExpr(pass, lastResult) {
		return false
	}
	hasNilReturn := false
	for _, stmt := range stmts {
		ast.Inspect(stmt, func(n ast.Node) bool {
			ret, ok := n.(*ast.ReturnStmt)
			if !ok || len(ret.Results) == 0 {
				return true
			}
			if isNilIdent(ret.Results[len(ret.Results)-1]) {
				hasNilReturn = true
				return false
			}
			return true
		})
		if hasNilReturn {
			return false
		}
	}
	return true
}

func isDefinitiveErrorConstructorExpr(pass *analysis.Pass, expr ast.Expr) bool {
	call, ok := stripParens(expr).(*ast.CallExpr)
	if !ok {
		return false
	}
	return isPackageFuncMatch(pass, call, "errors", func(name string) bool { return name == "New" }) ||
		isPackageFuncMatch(pass, call, "fmt", func(name string) bool { return name == "Errorf" })
}

func switchTagUsesReceiver(pass *analysis.Pass, tag ast.Expr, receiverName string) bool {
	if tag == nil || receiverName == "" {
		return false
	}
	if ident, ok := stripParensAndStar(tag).(*ast.Ident); ok {
		return ident.Name == receiverName
	}
	call, ok := stripParensAndStar(tag).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	// Only accept explicit conversions (e.g., string(v), int(v)).
	tv, ok := pass.TypesInfo.Types[call.Fun]
	if !ok || !tv.IsType() {
		return false
	}
	if ident, ok := stripParensAndStar(call.Args[0]).(*ast.Ident); ok {
		return ident.Name == receiverName
	}
	return false
}

// resolveConstantValue resolves an AST expression to a constant string or
// int value via the type checker. Handles both bare identifiers
// (case RuntimeNative:) and qualified selectors (case invowkfile.RuntimeNative:)
// that appear as named constants in switch case clauses.
// Returns "" if the expression is not a resolvable constant.
func resolveConstantValue(pass *analysis.Pass, expr ast.Expr) string {
	val, _ := resolveConstantValueOK(pass, expr)
	return val
}

func resolveConstantValueOK(pass *analysis.Pass, expr ast.Expr) (string, bool) {
	if pass == nil || pass.TypesInfo == nil || expr == nil {
		return "", false
	}
	var obj types.Object
	switch e := stripParens(expr).(type) {
	case *ast.Ident:
		obj = pass.TypesInfo.Uses[e]
	case *ast.SelectorExpr:
		obj = pass.TypesInfo.Uses[e.Sel]
	default:
		return "", false
	}
	if obj == nil {
		return "", false
	}
	constObj, ok := obj.(*types.Const)
	if !ok {
		return "", false
	}
	val := constObj.Val()
	switch val.Kind() {
	case constant.String:
		return constant.StringVal(val), true
	case constant.Int:
		return val.ExactString(), true
	default:
		return "", false
	}
}

// extractLiteralString extracts a comparable string from a case expression.
// Handles string literals (including empty ""), normalized integer literals
// (decimal/hex/octal/binary), and unary +/- integer literals.
func extractLiteralString(expr ast.Expr) (string, bool) {
	switch e := stripParens(expr).(type) {
	case *ast.BasicLit:
		switch e.Kind {
		case token.STRING:
			s, err := strconv.Unquote(e.Value)
			if err != nil {
				return e.Value, true
			}
			return s, true
		case token.INT:
			if n, err := strconv.ParseInt(e.Value, 0, 64); err == nil {
				return strconv.FormatInt(n, 10), true
			}
			return e.Value, true
		default:
			return "", false
		}
	case *ast.UnaryExpr:
		if e.Op != token.SUB && e.Op != token.ADD {
			return "", false
		}
		inner, ok := extractLiteralString(e.X)
		if !ok {
			return "", false
		}
		n, err := strconv.ParseInt(inner, 10, 64)
		if err != nil {
			return "", false
		}
		if e.Op == token.SUB {
			n = -n
		}
		return strconv.FormatInt(n, 10), true
	}
	return "", false
}

// findPackageCUESchema searches the package directory for files matching
// *_schema.cue and concatenates them. This handles packages with multiple
// schema files (e.g., types_schema.cue and config_schema.cue) where enums
// may be split across files. Returns the combined contents, the first
// filename (for diagnostics), and nil error. Returns (nil, "", nil) when
// no schema file exists.
func findPackageCUESchema(pass *analysis.Pass) ([]byte, string, error) {
	var pkgDir string
	for _, file := range pass.Files {
		if isTestFile(pass, file.Pos()) {
			continue
		}
		filename := pass.Fset.Position(file.Pos()).Filename
		if filename == "" {
			continue
		}
		pkgDir = filepath.Dir(filename)
		break
	}
	if pkgDir == "" {
		return nil, "", nil
	}

	entries, err := os.ReadDir(pkgDir)
	if err != nil {
		return nil, "", fmt.Errorf("reading package directory %s: %w", pkgDir, err)
	}

	var schemaNames []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), "_schema.cue") {
			schemaNames = append(schemaNames, entry.Name())
		}
	}
	if len(schemaNames) == 0 {
		return nil, "", nil
	}
	sort.Strings(schemaNames)

	// Concatenate all schema files. CUE supports multiple definitions in
	// a single compilation unit, so concatenation is semantically valid
	// for top-level #Definition declarations. Package declarations are
	// stripped to prevent compilation errors when merging files that each
	// have their own "package" line.
	var combined []byte
	for _, name := range schemaNames {
		data, readErr := os.ReadFile(filepath.Join(pkgDir, name))
		if readErr != nil {
			return nil, "", fmt.Errorf("reading CUE schema %s: %w", name, readErr)
		}
		data = stripCUEPackageDecl(data)
		combined = append(combined, data...)
		combined = append(combined, '\n')
	}
	return combined, filepath.Join(pkgDir, schemaNames[0]), nil
}

// extractCUEDisjunctionMembers compiles the CUE schema, looks up the value
// at cuePath, and extracts all concrete string/int leaf members from the
// disjunction. Supports top-level definitions (#RuntimeType) and nested
// field paths (#Config.container_engine).
//
// For nested paths with optional fields (field?:), LookupPath may fail.
// In that case, the function splits the path and iterates fields with
// cue.Optional(true) to find optional members.
func extractCUEDisjunctionMembers(schemaBytes []byte, schemaFilename, cuePath string) ([]string, error) {
	ctx := cuecontext.New()

	schemaVal := ctx.CompileBytes(schemaBytes, cue.Filename(schemaFilename))
	if err := schemaVal.Err(); err != nil {
		return nil, fmt.Errorf("compiling CUE schema: %w", err)
	}

	target := schemaVal.LookupPath(cue.ParsePath(cuePath))
	if target.Err() != nil {
		// LookupPath failed — try navigating manually for optional fields.
		resolved, err := lookupWithOptional(schemaVal, cuePath)
		if err != nil {
			return nil, fmt.Errorf("CUE path %q not found: %w", cuePath, err)
		}
		target = resolved
	}

	var members []string
	walkDisjunction(target, &members)
	return members, nil
}

// lookupWithOptional navigates a CUE value by splitting the path on dots
// and using Fields(cue.Optional(true)) at each step. This handles optional
// CUE fields (field?:) that LookupPath cannot find directly.
func lookupWithOptional(root cue.Value, path string) (cue.Value, error) {
	parts := strings.Split(path, ".")
	current := root

	for _, part := range parts {
		// Try direct lookup first (works for definitions like #Foo).
		next := current.LookupPath(cue.ParsePath(part))
		if next.Err() == nil {
			current = next
			continue
		}

		// Fall back to iterating fields with optional flag.
		trimmed := strings.TrimSuffix(part, "?")
		found := false
		iter, err := current.Fields(cue.Optional(true))
		if err != nil {
			return cue.Value{}, fmt.Errorf("iterating CUE fields: %w", err)
		}
		for iter.Next() {
			label := iter.Selector().String()
			label = strings.TrimSuffix(label, "?")
			if label == trimmed {
				current = iter.Value()
				found = true
				break
			}
		}
		if !found {
			return cue.Value{}, fmt.Errorf("field %q not found (including optional)", part)
		}
	}
	return current, nil
}

// walkDisjunction recursively walks a CUE value's disjunction tree,
// collecting concrete string and int leaf values.
func walkDisjunction(v cue.Value, out *[]string) {
	walkConstrainedDisjunction(v, v, out)
}

func walkConstrainedDisjunction(root, v cue.Value, out *[]string) {
	op, args := v.Expr()
	switch op {
	case cue.OrOp:
		for _, arg := range args {
			walkConstrainedDisjunction(root, arg, out)
		}
		return
	case cue.AndOp:
		var branches [][]cue.Value
		for _, arg := range args {
			var vals []cue.Value
			collectDisjunctionLeafValues(arg, &vals)
			if len(vals) > 0 {
				branches = append(branches, vals)
			}
		}
		if len(branches) > 0 {
			for _, candidate := range branches[0] {
				if root.Unify(candidate).Validate(cue.Concrete(true)) != nil {
					continue
				}
				if s, ok := cueValueToString(candidate); ok {
					*out = append(*out, s)
				}
			}
			return
		}
	}

	if root.Unify(v).Validate(cue.Concrete(true)) == nil {
		if s, ok := cueValueToString(v); ok {
			*out = append(*out, s)
		}
	}
}

func collectDisjunctionLeafValues(v cue.Value, out *[]cue.Value) {
	op, args := v.Expr()
	switch op {
	case cue.OrOp:
		for _, arg := range args {
			collectDisjunctionLeafValues(arg, out)
		}
		return
	case cue.AndOp:
		for _, arg := range args {
			collectDisjunctionLeafValues(arg, out)
		}
		return
	}
	if _, ok := cueValueToString(v); ok {
		*out = append(*out, v)
	}
}

// cueValueToString converts a concrete CUE value to a string for comparison
// with Go switch case literals. Returns the value and true for concrete
// string or int literals; returns "", false otherwise.
func cueValueToString(v cue.Value) (string, bool) {
	if s, err := v.String(); err == nil {
		return s, true
	}
	if i, err := v.Int64(); err == nil {
		return strconv.FormatInt(i, 10), true
	}
	return "", false
}

// sortedKeys returns the keys of a map[string]bool in sorted order
// for deterministic diagnostic output.
func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// sanitizeForPattern replaces dots (the pattern segment separator) with
// underscores so CUE member values don't confuse the exception matcher.
func sanitizeForPattern(s string) string {
	return strings.ReplaceAll(s, ".", "_")
}

// stripCUEPackageDecl removes CUE "package <name>" declaration lines from
// schema file contents. This is needed when concatenating multiple schema
// files — each file may have its own package declaration, but the combined
// content is compiled as a single CUE compilation unit.
func stripCUEPackageDecl(data []byte) []byte {
	parsed, err := cueparser.ParseFile("", data, cueparser.ParseComments)
	if err == nil && parsed != nil {
		filtered := make([]cueast.Decl, 0, len(parsed.Decls))
		for _, decl := range parsed.Decls {
			if _, isPkg := decl.(*cueast.Package); isPkg {
				continue
			}
			filtered = append(filtered, decl)
		}
		parsed.Decls = filtered
		if formatted, fmtErr := cueformat.Node(parsed); fmtErr == nil {
			return formatted
		}
	}
	result := make([]byte, 0, len(data))
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		if bytes.HasPrefix(bytes.TrimSpace(line), []byte("package ")) {
			continue
		}
		result = append(result, line...)
		result = append(result, '\n')
	}
	return result
}
