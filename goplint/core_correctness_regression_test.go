// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
)

func runRegressionAnalyzer(
	t *testing.T,
	files map[string]string,
	flags map[string]string,
	pkgs ...string,
) []analysis.Diagnostic {
	t.Helper()

	root := t.TempDir()
	srcRoot := filepath.Join(root, "src")
	for relPath, content := range files {
		fullPath := filepath.Join(srcRoot, filepath.FromSlash(relPath))
		if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", fullPath, err)
		}
		if err := os.WriteFile(fullPath, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", fullPath, err)
		}
	}

	analyzer := NewAnalyzer()
	for k, v := range flags {
		if err := analyzer.Flags.Set(k, v); err != nil {
			t.Fatalf("set flag %s=%s: %v", k, v, err)
		}
	}

	analysistestParallelLimiter <- struct{}{}
	defer func() { <-analysistestParallelLimiter }()

	results := analysistest.Run(t, root, analyzer, pkgs...)
	seen := make(map[string]bool)
	var diags []analysis.Diagnostic
	for _, res := range results {
		if res == nil {
			continue
		}
		for _, d := range res.Diagnostics {
			key := fmt.Sprintf("%s|%s|%s", res.Pass.Fset.Position(d.Pos), d.Category, d.Message)
			if seen[key] {
				continue
			}
			seen[key] = true
			diags = append(diags, d)
		}
	}
	return diags
}

func assertHasCategory(t *testing.T, diags []analysis.Diagnostic, category string, wantCount int) {
	t.Helper()
	got := 0
	var msgs []string
	for _, d := range diags {
		if d.Category == category {
			got++
		}
		msgs = append(msgs, fmt.Sprintf("[%s] %s", d.Category, d.Message))
	}
	if got != wantCount {
		t.Fatalf("category %q count = %d, want %d; all diagnostics:\n%s", category, got, wantCount, strings.Join(msgs, "\n"))
	}
}

func assertNoRegressionCategory(t *testing.T, diags []analysis.Diagnostic, category string) {
	t.Helper()
	assertHasCategory(t, diags, category, 0)
}

func TestCoreTypecheckAndStructuralRegressions(t *testing.T) {
	t.Parallel()

	t.Run("validatable_structs_not_polluted_by_field_or_var_names", func(t *testing.T) {
		t.Parallel()
		diags := runRegressionAnalyzer(t, map[string]string{
			"p/p.go": `package p

type ValidID string

func (v ValidID) Validate() error { return nil }
func (v ValidID) String() string  { return string(v) }

type Holder struct { // want "no //goplint:validate-all directive"
	Plain ValidID
}

type Plain struct { // want "has 1 validatable field\\(s\\) but no Validate\\(\\) method"
	ID ValidID
}

func NewHolder(id ValidID) (*Holder, error) {
	h := &Holder{Plain: id}
	if err := h.Validate(); err != nil {
		return nil, err
	}
	return h, nil
}

func (h Holder) Validate() error { return h.Plain.Validate() }

func NewPlain(id ValidID) Plain { return Plain{ID: id} }
`,
		}, map[string]string{
			"check-constructor-return-error": "true",
			"check-validate-delegation":      "true",
			"suggest-validate-all":           "true",
		}, "p")

		assertNoRegressionCategory(t, diags, CategoryMissingConstructorErrorReturn)
		assertNoRegressionCategory(t, diags, CategoryIncompleteValidateDelegation)
		assertHasCategory(t, diags, CategorySuggestValidateAll, 1)
		assertHasCategory(t, diags, CategoryMissingStructValidateFields, 1)
	})

	t.Run("generic_validatable_type_param_and_flag_value_and_nested_struct_and_methods", func(t *testing.T) {
		t.Parallel()
		diags := runRegressionAnalyzer(t, map[string]string{
			"p/p.go": `package p

type ValidString interface {
	~string
	Validate() error
}

func Parse[T ValidString](v T) T { return v }

type Mode string

func (m *Mode) Set(raw string) error {
	*m = Mode(raw)
	return nil
}

type Outer struct {
	Inner struct {
		Raw string // want "struct field p\\.Outer\\.Inner\\.Raw uses primitive type string"
	}
}

type S struct{}

func (s *S) init(raw string) int { // want "parameter \"raw\" of p\\.S\\.init uses primitive type string" "return value of p\\.S\\.init uses primitive type int"
	return len(raw)
}
`,
		}, nil, "p")

		assertHasCategory(t, diags, CategoryPrimitive, 3)
	})

	t.Run("redundant_conversion_requires_exact_underlying_and_honors_inline_ignore", func(t *testing.T) {
		t.Parallel()
		diags := runRegressionAnalyzer(t, map[string]string{
			"p/p.go": `package p

type A int64
type B int64
type F1 float64
type F2 float64

func Narrow(a A) B  { return B(int32(a)) }
func Trunc(x F1) F2 { return F2(int(x)) }
func Raw(a A) int64 { return int64(int32(a)) } // want "return value of p\\.Raw uses primitive type int64"

func TrueRedundant(a A) B { return B(int64(a)) } // want "redundant intermediate conversion to int64"

func IgnoredRedundant(a A) B {
	return B(int64(a)) //goplint:ignore
}
`,
		}, map[string]string{
			"check-redundant-conversion": "true",
		}, "p")

		assertHasCategory(t, diags, CategoryRedundantConversion, 1)
	})

	t.Run("func_options_order_generic_alias_and_initialism", func(t *testing.T) {
		t.Parallel()
		diags := runRegressionAnalyzer(t, map[string]string{
			"p/p.go": `package p

type Host string
type ID string

func WithHost(h Host) ConfigOption { return func(c *Config) { c.host = h } }
func WithID(id ID) ConfigOption    { return func(c *Config) { c.id = id } }

type Opt = ConfigOption
type ConfigOption func(*Config)

type Config struct {
	host Host
	id   ID
}

func NewConfig(opts ...Opt) *Config { return &Config{} }

type Box[T any] struct {
	val T
	cb  func(T)
}
type BoxOption[T any] func(*Box[T])

func NewBox[T any](opts ...BoxOption[T]) *Box[T] { return &Box[T]{} }
func WithVal[T any](v T) BoxOption[T]            { return func(b *Box[T]) { b.val = v } }
func WithCb[T any](cb func(T)) BoxOption[T]      { return func(b *Box[T]) { b.cb = cb } }
`,
		}, map[string]string{
			"check-func-options": "true",
		}, "p")

		assertNoRegressionCategory(t, diags, CategoryMissingFuncOptions)
		assertNoRegressionCategory(t, diags, CategoryWrongFuncOptionType)
	})

	t.Run("promoted_methods_aliases_and_ctor_sig_disambiguation", func(t *testing.T) {
		t.Parallel()
		diags := runRegressionAnalyzer(t, map[string]string{
			"other/other.go": `package other

type Config struct{} // want "exported struct other\\.Config has no NewConfig\\(\\) constructor"
`,
			"p/p.go": `package p

import "other"

type Err = error
type Str = string
type ID string
type IDAlias = ID

func (id IDAlias) Validate() Err { return nil }
func (id IDAlias) String() Str   { return string(id) }

type Base struct{ id ID }

func (b Base) Validate() error { return b.id.Validate() }
func NewBase(id ID) (*Base, error) {
	b := &Base{id: id}
	return b, b.Validate()
}

type Derived struct{ Base }

func NewDerived(id ID) (*Derived, error) {
	d := &Derived{Base: Base{id: id}}
	if err := d.Validate(); err != nil {
		return nil, err
	}
	return d, nil
}

type BaseErr struct{}

func (BaseErr) Error() string { return "boom" }

type Failure struct{ BaseErr }

type Cfg struct{}
type CfgPtr = *Cfg

func NewCfg() CfgPtr          { return &Cfg{} }
func (c Cfg) Validate() error { return nil }

type AliasStruct = struct{ id ID }

type Client struct{}

func NewClient() *Client         { return &Client{} }
func (c Client) Validate() error { return nil }

type Pool struct{}

func NewPool() *Pool           { return &Pool{} }
func NewClientPool() *Pool     { return &Pool{} }
func (p Pool) Validate() error { return nil }

type Config struct{} // want "exported struct p\\.Config has no NewConfig\\(\\) constructor"

func NewConfig() *other.Config { return &other.Config{} } // want "constructor NewConfig\\(\\) for p\\.Config returns Config, expected Config"
`,
		}, map[string]string{
			"check-validate":            "true",
			"check-stringer":            "true",
			"check-constructors":        "true",
			"check-constructor-sig":     "true",
			"check-struct-validate":     "true",
			"check-validate-delegation": "true",
		}, "other", "p")

		assertNoRegressionCategory(t, diags, CategoryMissingValidate)
		assertNoRegressionCategory(t, diags, CategoryWrongValidateSig)
		assertNoRegressionCategory(t, diags, CategoryMissingStringer)
		assertNoRegressionCategory(t, diags, CategoryWrongStringerSig)
		assertNoRegressionCategory(t, diags, CategoryMissingStructValidate)
		assertNoRegressionCategory(t, diags, CategoryIncompleteValidateDelegation)
		assertHasCategory(t, diags, CategoryWrongConstructorSig, 1)
	})
}

func TestDelegationUsageNonZeroAndExcludeRegressions(t *testing.T) {
	t.Parallel()

	t.Run("delegation_guards_loops_and_generic_embeds", func(t *testing.T) {
		t.Parallel()
		diags := runRegressionAnalyzer(t, map[string]string{
			"p/p.go": `package p

type ID string

func (id ID) Validate() error { return nil }

func checkID(id ID) error   { return id.Validate() }
func checkPtr(id *ID) error { return id.Validate() }

type BadConditional struct{ ID ID } // want "does not delegate to field ID"

func (b BadConditional) Validate() error {
	if len(b.ID) > 5 {
		if err := b.ID.Validate(); err != nil {
			return err
		}
	}
	return nil
}

type NilGuard struct{ ID ID }

func (n *NilGuard) Validate() error {
	if n != nil {
		return n.ID.Validate()
	}
	return nil
}

type AndGuard struct{ ID ID }

func (a AndGuard) Validate() error {
	if a.ID != "" && a.ID.Validate() != nil {
		return a.ID.Validate()
	}
	return nil
}

type List struct{ Items []ID }

func (l List) Validate() error {
	for _, item := range l.Items {
		err := checkID(item)
		if err != nil {
			return err
		}
	}
	return nil
}

type CStyleList struct{ Items []ID }

func (l CStyleList) Validate() error {
	for i := 0; i < len(l.Items); i++ {
		if err := l.Items[i].Validate(); err != nil {
			return err
		}
	}
	return nil
}

type PtrArg struct{ ID ID }

func (p *PtrArg) Validate() error { return checkPtr(&p.ID) }

type Box[T any] struct{ V T }

func (b Box[T]) Validate() error { return nil }

type EmbedGeneric struct{ Box[int] } // want "does not delegate to field Box"

func (e EmbedGeneric) Validate() error { return nil }
`,
		}, map[string]string{
			"check-validate-delegation": "true",
		}, "p")

		assertHasCategory(t, diags, CategoryIncompleteValidateDelegation, 2)
	})

	t.Run("validate_usage_and_constructor_error_usage_patterns", func(t *testing.T) {
		t.Parallel()
		diags := runRegressionAnalyzer(t, map[string]string{
			"p/p.go": `package p

type ID string

func (id ID) Validate() error { return nil }

type Box[T any] struct{ V T }

func NewBox[T any](v T) (*Box[T], error) { return &Box[T]{V: v}, nil }

func BadUsage(id ID) {
	defer id.Validate()  // want "Validate\\(\\) result discarded"
	go id.Validate()     // want "Validate\\(\\) result discarded"
	_ = (id.Validate())  // want "Validate\\(\\) result discarded"
	(id.Validate)()      // want "Validate\\(\\) result discarded"

	b, _ := NewBox[int](1) // want "constructor NewBox error return assigned to blank identifier"
	NewBox[int](2)         // want "constructor NewBox error return assigned to blank identifier"
	_ = b
}

func IgnoredUsage(id ID) {
	defer id.Validate()    //goplint:ignore
	_, _ = NewBox[int](1)  //goplint:ignore
}
`,
		}, map[string]string{
			"check-validate-usage":          "true",
			"check-constructor-error-usage": "true",
		}, "p")

		assertHasCategory(t, diags, CategoryUnusedValidateResult, 4)
		assertHasCategory(t, diags, CategoryUnusedConstructorError, 2)
	})

	t.Run("cross_package_nonzero_validate_and_exclude_paths", func(t *testing.T) {
		t.Parallel()

		cfgPath := filepath.Join(t.TempDir(), "exceptions.toml")
		const cfgBody = `[settings]
include_packages = ["consumer"]
exclude_paths = ["excluded/"]
`
		if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}

		diags := runRegressionAnalyzer(t, map[string]string{
			"dep/dep.go": `package dep

type Secret string // want Secret:"nonzero"

//goplint:nonzero
func (s Secret) Validate() error { return nil }
`,
			"consumer/keep.go": `package consumer

import "dep"

type Keep struct { // want "has 1 validatable field\\(s\\) but no Validate\\(\\) method"
	S dep.Secret // want "uses nonzero type Secret as value"
}

type IgnoredStruct struct {
	S dep.Secret
} //goplint:ignore
`,
			"consumer/excluded/skip.go": `package consumer

import "dep"

type ValidID string

func (v ValidID) Validate() error { return nil }

type ExcludedStruct struct {
	ID ValidID
	S  dep.Secret
}
`,
		}, map[string]string{
			"config":                    cfgPath,
			"check-nonzero":             "true",
			"check-validate-delegation": "true",
			"suggest-validate-all":      "true",
		}, "dep", "consumer", "consumer/excluded")

		assertHasCategory(t, diags, CategoryNonZeroValueField, 1)
		assertHasCategory(t, diags, CategoryMissingStructValidateFields, 1)
		assertNoRegressionCategory(t, diags, CategorySuggestValidateAll)
	})
}

func TestDirectiveEnumSyncAndDomainRegressions(t *testing.T) {
	t.Parallel()

	t.Run("directives_prose_nolint_trailing_and_nested_enum_sync", func(t *testing.T) {
		t.Parallel()
		diags := runRegressionAnalyzer(t, map[string]string{
			"p/schema_schema.cue": `package p

#Config: {
	engine: (*"docker" | "podman" | "") & string
	mode?:  (*"a" | "b") & string
	code?:  (-1 | 16 | 32) & int
}
`,
			"p/p.go": `package p

import "errors"

// goplint: this prose comment must not trigger unknown-directive!
type Foo struct {
	Label string //nolint:goplint // standard golangci-lint reason suffix
}

type Raw string //goplint:ignore -- trailing ignore directive

//goplint:enum-cue=#Config.engine
type Engine string

func (e Engine) Validate() error {
	switch e {
	case "", "docker", "podman":
		return nil
	case "bad":
		return errors.New("rejected")
	}
	return errors.New("unknown")
}

//goplint:enum-cue=#Config.code
type Code int // want "CUE member \"32\" \\(at #Config\\.code\\) is missing"

func (c Code) Validate() error {
	switch c {
	case -1, 0x10:
		return nil
	}
	return errors.New("bad")
}
`,
		}, map[string]string{
			"check-validate":  "true",
			"check-enum-sync": "true",
		}, "p")

		assertNoRegressionCategory(t, diags, CategoryUnknownDirective)
		assertNoRegressionCategory(t, diags, CategoryPrimitive)
		assertNoRegressionCategory(t, diags, CategoryMissingValidate)
		assertNoRegressionCategory(t, diags, CategoryEnumCueExtraGo)
		assertHasCategory(t, diags, CategoryEnumCueMissingGo, 1)
	})

	t.Run("cross_platform_path_and_pathmatrix_regressions", func(t *testing.T) {
		t.Parallel()
		diags := runRegressionAnalyzer(t, map[string]string{
			"pathmatrix/pathmatrix.go": `package pathmatrix

const (
	InputUNC             = "\\\\server\\share"
	InputWindowsDriveAbs = "C:\\abs"
	InputWindowsRooted   = "\\abs"
)

//goplint:ignore
type PlatformOverride struct {
	UNC *int
}

//goplint:ignore
type Expectations struct {
	UNC       int
	OnWindows *PlatformOverride
}

//goplint:ignore
func PassRelative(s string) int { return 0 }
`,
			"p/p.go": `package p

import (
	"path/filepath"
	"strings"
)

//goplint:cue-fed-path
type WorkDir string // want WorkDir:"cue-fed-path"

func (w WorkDir) String() string { return string(w) }

func SafeGuardedAlias(wd WorkDir) bool {
	if strings.HasPrefix(string(wd), "/") {
		return true
	}
	s := string(wd)
	cleaned := filepath.Clean(s)
	return filepath.IsAbs(cleaned)
}

func UnrelatedBranchUnsafe(wd WorkDir, flag bool) bool {
	if flag {
		_ = strings.HasPrefix(string(wd), "/")
	}
	return filepath.IsAbs(string(wd)) // want "filepath\\.IsAbs called on WorkDir value"
}

func NonReturningTopIfUnsafe(wd WorkDir) bool {
	if strings.HasPrefix(string(wd), "/") {
		_ = len(wd)
	}
	return filepath.IsAbs(string(wd)) // want "filepath\\.IsAbs called on WorkDir value"
}

func ClosureGuardDoesNotLeak(wd WorkDir) bool {
	_ = func() bool { return strings.HasPrefix(string(wd), "/") }
	return filepath.IsAbs(string(wd)) // want "filepath\\.IsAbs called on WorkDir value"
}

func MissedTrimPrefix(wd WorkDir) bool {
	return filepath.IsAbs(strings.TrimPrefix(string(wd), "./")) // want "filepath\\.IsAbs called on WorkDir value"
}

func SafeValueSpec() bool {
	var raw = "/"
	var native = filepath.FromSlash(raw)
	return filepath.IsAbs(filepath.Clean(native)) // want "filepath\\.IsAbs called on filepath\\.FromSlash result"
}
`,
			"p/p_test.go": `package p

import (
	"pathmatrix"
	"testing"
)

func makeOverride() *pathmatrix.PlatformOverride { return &pathmatrix.PlatformOverride{} }

func TestElidedAndOverride(t *testing.T) {
	u := pathmatrix.InputUNC
	_ = []pathmatrix.Expectations{
		{UNC: pathmatrix.PassRelative(pathmatrix.InputUNC)},                              // want "pathmatrix\\.PassRelative on platform-divergent vector UNC"
		{UNC: pathmatrix.PassRelative(u)},                                                // want "pathmatrix\\.PassRelative on platform-divergent vector UNC"
		{UNC: pathmatrix.PassRelative(pathmatrix.InputUNC), OnWindows: makeOverride()},
		{UNC: pathmatrix.PassRelative(pathmatrix.InputUNC)}, //goplint:ignore
	}
}
`,
		}, map[string]string{
			"check-cross-platform-paths": "true",
			"check-pathmatrix-divergent": "true",
		}, "pathmatrix", "p")

		assertHasCategory(t, diags, CategoryCrossPlatformPath, 5)
		assertHasCategory(t, diags, CategoryPathmatrixDivergent, 2)
	})

	t.Run("windows_pitfalls_and_test_home_env_regressions", func(t *testing.T) {
		t.Parallel()
		diags := runRegressionAnalyzer(t, map[string]string{
			"github.com/spf13/cobra/cobra.go": `package cobra

import "context"

type Command struct {
	RunE func(*Command, []string) error
}

func (c *Command) Context() context.Context { return context.Background() }
`,
			"p/p.go": `package p

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func setupPipes(cmd *exec.Cmd) error { return nil }

func SafeCmd(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, "echo")
	if err := setupPipes(cmd); err != nil {
		return err
	}
	cmd.WaitDelay = time.Second
	return cmd.Run()
}

func BadVarCmd(ctx context.Context) error {
	var cmd = exec.CommandContext(ctx, "echo")
	cmd.WaitDelay = 0
	return cmd.Run() // want "without setting Cmd\\.WaitDelay"
}

func ResetWaitDelayCmd(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, "echo")
	cmd.WaitDelay = time.Second
	cmd.WaitDelay = 0
	return cmd.Run() // want "without setting Cmd\\.WaitDelay"
}

func ValidateHostPath(hostPath string) error { // want "parameter \"hostPath\" of p\\.ValidateHostPath uses primitive type string"
	_ = filepath.Clean(hostPath)
	return nil
}

//goplint:cue-fed-path
type ContainerfilePath string // want ContainerfilePath:"cue-fed-path"

func (c ContainerfilePath) Validate() error {
	_ = filepath.Clean(string(c)) // want "CUE-fed or repo-relative path"
	return nil
}

func SafeContainment(cand, base string) bool { // want "parameter \"cand\" of p\\.SafeContainment uses primitive type string" "parameter \"base\" of p\\.SafeContainment uses primitive type string"
	c := filepath.Clean(cand)
	b := filepath.Clean(base)
	return strings.HasPrefix(c, b) && (len(c) == len(b) || c[len(b)] == filepath.Separator)
}

func BadInlineContainment(a, b string) bool { // want "parameter \"a\" of p\\.BadInlineContainment uses primitive type string" "parameter \"b\" of p\\.BadInlineContainment uses primitive type string"
	return strings.HasPrefix(filepath.Clean(a), filepath.Clean(b)) // want "cleaned path containment uses strings\\.HasPrefix"
}

type FilesystemPath string

func FormatErr(p FilesystemPath, msg string) string { // want "parameter \"msg\" of p\\.FormatErr uses primitive type string" "return value of p\\.FormatErr uses primitive type string"
	return string(p) + ":" + msg
}

func BadSprintfMount(hostPath FilesystemPath, containerTarget string) string { // want "parameter \"containerTarget\" of p\\.BadSprintfMount uses primitive type string" "return value of p\\.BadSprintfMount uses primitive type string"
	return fmt.Sprintf("%s:%s", hostPath, containerTarget) // want "formatted before filepath\\.ToSlash"
}

func DefensiveCobraFallback(cmd *cobra.Command) context.Context {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	return ctx
}

func NewCobraWithBadRunE() *cobra.Command {
	return &cobra.Command{
		RunE: func(cmd *cobra.Command, _ []string) error {
			_ = context.Background() // want "calls context\\.Background\\(\\)"
			return nil
		},
	}
}
`,
			"p/unix_only_test.go": `//go:build !windows

package p

import "testing"

func TestUnixHomeOnly(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
}
`,
			"p/integration_tag_test.go": `//go:build windows || linux

package p

import "testing"

func TestIntegrationTagStillCheckedOnWindows(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // want "sets HOME directly"
}
`,
			"p/cross_test.go": `package p

import "testing"

func TestPairedHomeAndUserProfile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
}
`,
		}, map[string]string{
			"check-command-waitdelay":         "true",
			"check-cue-fed-path-native-clean": "true",
			"check-path-boundary-prefix":      "true",
			"check-volume-mount-host-toslash": "true",
			"check-cobra-command-context":     "true",
			"check-test-home-env":             "true",
		}, "github.com/spf13/cobra", "p")

		assertHasCategory(t, diags, CategoryMissingCommandWaitDelay, 2)
		assertHasCategory(t, diags, CategoryCueFedPathNativeClean, 1)
		assertHasCategory(t, diags, CategoryPathBoundaryPrefix, 1)
		assertHasCategory(t, diags, CategoryVolumeMountHostToSlash, 1)
		assertHasCategory(t, diags, CategoryCobraCommandContext, 1)
		assertHasCategory(t, diags, CategoryTestHomeEnvPlatform, 1)
	})
}

func TestFindingIDConfigAndSinkRegressions(t *testing.T) {
	t.Parallel()

	t.Run("semantic_node_key_selects_call_expr_not_selector_prefix", func(t *testing.T) {
		t.Parallel()
		const src = `package p

import "path/filepath"

func f() {
	_ = filepath.IsAbs("x")
}
`
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		var call *ast.CallExpr
		ast.Inspect(file, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				call = c
				return false
			}
			return true
		})
		if call == nil {
			t.Fatal("missing call")
		}
		pass := &analysis.Pass{
			Fset:      fset,
			Files:     []*ast.File{file},
			TypesInfo: &types.Info{},
		}
		_, _, site := semanticFindingNodes(pass, call.Pos())
		if site != call {
			t.Fatalf("semanticFindingNodes selected %T, want *ast.CallExpr", site)
		}
	})

	t.Run("config_rejects_empty_exclude_paths_and_prevents_4seg_collision", func(t *testing.T) {
		t.Parallel()
		cfgPath := filepath.Join(t.TempDir(), "empty_exclude.toml")
		if err := os.WriteFile(cfgPath, []byte("[settings]\nexclude_paths = [\"\"]\n"), 0o600); err != nil {
			t.Fatalf("write: %v", err)
		}
		if _, err := loadConfig(cfgPath, true); err == nil {
			t.Fatal("expected error for empty exclude_paths entry")
		}

		cfg := &ExceptionConfig{
			Exceptions: []Exception{{Pattern: "Recv.Method.*", Reason: "scoped"}},
		}
		if cfg.isExcepted("other.Recv.Method.param") {
			t.Fatal("3-segment pattern must not match 4-segment qualified name across packages")
		}
	})

	t.Run("concurrent_finding_sink_writes_are_well_formed_jsonl", func(t *testing.T) {
		t.Parallel()
		streamPath := filepath.Join(t.TempDir(), "findings.jsonl")
		var wg sync.WaitGroup
		const workers = 16
		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				writeFindingStreamRecord(streamPath, FindingStreamRecord{
					Category: "primitive",
					ID:       fmt.Sprintf("id-%d", idx),
					Message:  strings.Repeat("x", 1024),
				}, nil, nil)
			}(i)
		}
		wg.Wait()

		data, err := os.ReadFile(streamPath)
		if err != nil {
			t.Fatalf("read findings stream: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) != workers {
			t.Fatalf("jsonl line count = %d, want %d", len(lines), workers)
		}
		seenIDs := make(map[string]bool, workers)
		for idx, line := range lines {
			var rec FindingStreamRecord
			if err := json.Unmarshal([]byte(line), &rec); err != nil {
				t.Fatalf("line %d invalid JSON: %v\n%s", idx, err, line)
			}
			seenIDs[rec.ID] = true
		}
		if len(seenIDs) != workers {
			t.Fatalf("decoded unique IDs = %d, want %d", len(seenIDs), workers)
		}
	})

	t.Run("constraint_excludes_windows_build_tags", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			tag  string
			want bool
		}{
			{tag: "//go:build !windows", want: true},
			{tag: "//go:build unix", want: true},
			{tag: "//go:build linux || darwin", want: true},
			{tag: "//go:build integration", want: false},
			{tag: "//go:build arm64 && !cgo", want: false},
			{tag: "//go:build windows || linux", want: false},
		}
		for _, tc := range cases {
			expr, err := constraint.Parse(tc.tag)
			if err != nil {
				t.Fatalf("parse %q: %v", tc.tag, err)
			}
			if got := constraintExcludesWindows(expr); got != tc.want {
				t.Errorf("constraintExcludesWindows(%q) = %v, want %v", tc.tag, got, tc.want)
			}
		}
	})
}
