// Package archcheck mechanically enforces DeBrowser's architectural,
// security, frontend, and documentation invariants via Go tests
// (go/ast, reflect, and repository file checks).
package archcheck_test

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/KPP69/DeBrowser/internal/model"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate go.mod from %s", wd)
		}
		dir = parent
	}
}

// TestSecretModelFieldsHiddenFromJSON enforces that secret/sensitive fields
// in internal/model carry json:"-" so they are never serialized to frontend
// bindings or JSON logs.
func TestSecretModelFieldsHiddenFromJSON(t *testing.T) {
	requiredHidden := []struct {
		typ   reflect.Type
		field string
	}{
		{reflect.TypeOf(model.ProxySource{}), "SubscriptionURL"},
		{reflect.TypeOf(model.ProxySource{}), "FileName"},
		{reflect.TypeOf(model.ProxyNode{}), "ConfigJSON"},
	}

	for _, tc := range requiredHidden {
		f, ok := tc.typ.FieldByName(tc.field)
		if !ok {
			t.Errorf("%s.%s not found", tc.typ.Name(), tc.field)
			continue
		}
		if tag := f.Tag.Get("json"); tag != "-" {
			t.Errorf("%s.%s must have json:\"-\", got json:%q", tc.typ.Name(), tc.field, tag)
		}
	}

	// Scan all model structs for sensitive field name patterns.
	sensitiveName := regexp.MustCompile(`(?i)(secret|password|token|subscriptionurl|configjson|cookie|privatekey)`)
	allModels := []any{
		model.Instance{},
		model.InstanceRuntime{},
		model.ProfileDirInfo{},
		model.ExternalBrowser{},
		model.BookmarkNode{},
		model.ProxySource{},
		model.ProxyNode{},
		model.InstanceProxyBinding{},
	}
	for _, m := range allModels {
		rt := reflect.TypeOf(m)
		for i := 0; i < rt.NumField(); i++ {
			f := rt.Field(i)
			if sensitiveName.MatchString(f.Name) {
				if tag := f.Tag.Get("json"); tag != "-" {
					t.Errorf("sensitive field %s.%s must have json:\"-\", got json:%q", rt.Name(), f.Name, tag)
				}
			}
		}
	}
}

func collectProdGoFiles(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	// Root main*.go files
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read repo root: %v", err)
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), "main") && strings.HasSuffix(e.Name(), ".go") && !strings.HasSuffix(e.Name(), "_test.go") {
			files = append(files, filepath.Join(root, e.Name()))
		}
	}
	// All internal/**/*.go production files
	err = filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/: %v", err)
	}
	return files
}

var lowerLayerPackages = map[string]bool{
	"store":           true,
	"database":        true,
	"paths":           true,
	"logging":         true,
	"mihomo":          true,
	"cdp":             true,
	"chromebookmarks": true,
	"runner":          true,
	"winmgr":          true,
	"settings":        true,
	"singleinstance":  true,
	"config":          true,
	"lifecycle":       true,
	"capture":         true,
	"version":         true,
}

func checkLayeringFile(relSlash string, file *ast.File) []string {
	var errs []string
	var pkgDir string
	if strings.HasPrefix(relSlash, "internal/") {
		parts := strings.Split(relSlash, "/")
		if len(parts) >= 2 {
			pkgDir = parts[1]
		}
	}
	for _, imp := range file.Imports {
		impPath := strings.Trim(imp.Path.Value, `"`)
		if pkgDir == "model" && strings.Contains(impPath, "DeBrowser/internal/") {
			errs = append(errs, relSlash+": internal/model must not import internal package "+strconv.Quote(impPath))
		}
		if pkgDir == "service" && (impPath == "database/sql" || strings.HasPrefix(impPath, "modernc.org/sqlite")) {
			errs = append(errs, relSlash+": internal/service must not import "+strconv.Quote(impPath)+" (SQL belongs in internal/store)")
		}
		if lowerLayerPackages[pkgDir] {
			if strings.HasSuffix(impPath, "/internal/service") || strings.Contains(impPath, "/internal/service/") ||
				strings.HasSuffix(impPath, "/internal/app") || strings.Contains(impPath, "/internal/app/") {
				errs = append(errs, relSlash+": lower-layer package internal/"+pkgDir+" must not import "+strconv.Quote(impPath))
			}
		}
	}
	return errs
}

func checkPortableBoundaryFile(relSlash string, file *ast.File) []string {
	var errs []string
	inPaths := strings.HasPrefix(relSlash, "internal/paths/")
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == "os" {
					switch sel.Sel.Name {
					case "UserConfigDir", "UserCacheDir", "UserHomeDir":
						errs = append(errs, relSlash+": forbidden call os."+sel.Sel.Name+" (portable-only invariant)")
					case "Getenv", "LookupEnv":
						if len(node.Args) > 0 {
							if lit, ok := node.Args[0].(*ast.BasicLit); ok {
								envName := strings.ToUpper(strings.Trim(lit.Value, "`\""))
								if envName == "APPDATA" || envName == "LOCALAPPDATA" {
									errs = append(errs, relSlash+": forbidden "+envName+" lookup (portable-only invariant)")
								}
							}
						}
					}
				}
			}
		case *ast.BasicLit:
			if !inPaths && node.Kind == token.STRING {
				val := strings.Trim(node.Value, "`\"")
				if val == "debrowser.db" || val == "settings.json" || val == "webview2-data" {
					errs = append(errs, relSlash+": hardcoded portable path literal "+strconv.Quote(val)+" outside internal/paths")
				}
			}
		}
		return true
	})
	return errs
}

func checkLoopbackOnlyFile(relSlash string, file *ast.File) []string {
	var errs []string
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == "net" && sel.Sel.Name == "Listen" && len(node.Args) >= 2 {
					if netLit, ok := node.Args[0].(*ast.BasicLit); ok && netLit.Kind == token.STRING {
						network := strings.Trim(netLit.Value, "`\"")
						if strings.HasPrefix(network, "tcp") {
							addrLit, ok := node.Args[1].(*ast.BasicLit)
							if !ok || addrLit.Kind != token.STRING {
								errs = append(errs, relSlash+": net.Listen("+strconv.Quote(network)+", ...) must bind explicit 127.0.0.1 literal")
							} else {
								addr := strings.Trim(addrLit.Value, "`\"")
								if !strings.HasPrefix(addr, "127.0.0.1:") {
									errs = append(errs, relSlash+": net.Listen("+strconv.Quote(network)+", "+strconv.Quote(addr)+") must bind 127.0.0.1 only")
								}
							}
						}
					}
				}
			}
		case *ast.BasicLit:
			if node.Kind == token.STRING {
				val, err := strconv.Unquote(node.Value)
				if err != nil {
					val = strings.Trim(node.Value, "`\"")
				}
				lower := strings.ToLower(val)
				if strings.Contains(lower, "allow-lan: true") || strings.Contains(lower, "0.0.0.0") {
					errs = append(errs, relSlash+": non-loopback bind literal "+strconv.Quote(val)+" is forbidden")
				}
				for _, line := range strings.Split(val, "\n") {
					trimmed := strings.TrimSpace(line)
					if strings.HasPrefix(trimmed, "external-controller:") {
						rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "external-controller:"))
						if !strings.HasPrefix(rest, "127.0.0.1:") {
							errs = append(errs, relSlash+": Mihomo external-controller must bind 127.0.0.1, got "+strconv.Quote(trimmed))
						}
					}
					if strings.HasPrefix(trimmed, "listen:") {
						rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "listen:"))
						if rest != "127.0.0.1" && !strings.HasPrefix(rest, "127.0.0.1:") {
							errs = append(errs, relSlash+": Mihomo listen address must be 127.0.0.1, got "+strconv.Quote(trimmed))
						}
					}
				}
			}
		}
		return true
	})
	return errs
}

func checkNoMkdirTempFile(relSlash string, file *ast.File) []string {
	var errs []string
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == "os" && sel.Sel.Name == "MkdirTemp" {
				errs = append(errs, relSlash+": forbidden os.MkdirTemp in test (use t.TempDir())")
			}
		}
		return true
	})
	return errs
}

// TestArchitectureLayering enforces:
//  1. Complete layering DAG: internal/model imports no internal/*;
//     internal/service imports no database/sql or sqlite; lower-layer packages
//     never import internal/service or internal/app.
//  2. Portable boundary across both main*.go and internal/**/*.go: no
//     os.UserConfigDir/UserCacheDir/UserHomeDir, no APPDATA/LOCALAPPDATA,
//     and portable root filenames live exclusively in internal/paths.
func TestArchitectureLayering(t *testing.T) {
	root := repoRoot(t)
	fset := token.NewFileSet()

	for _, path := range collectProdGoFiles(t, root) {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatalf("rel %s: %v", path, err)
		}
		relSlash := filepath.ToSlash(rel)
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Errorf("parse %s: %v", relSlash, err)
			continue
		}
		for _, e := range checkLayeringFile(relSlash, file) {
			t.Error(e)
		}
		for _, e := range checkPortableBoundaryFile(relSlash, file) {
			t.Error(e)
		}
	}

	t.Run("negative_portable_boundary", func(t *testing.T) {
		bad := `package main
import "os"
func f() { _, _ = os.UserHomeDir(); _ = os.Getenv("LOCALAPPDATA") }
`
		f, err := parser.ParseFile(token.NewFileSet(), "main.go", bad, 0)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		got := checkPortableBoundaryFile("main.go", f)
		if len(got) < 2 {
			t.Fatalf("expected >=2 portable boundary violations, got %v", got)
		}
	})

	t.Run("negative_layering_dag", func(t *testing.T) {
		bad := `package store
import _ "github.com/KPP69/DeBrowser/internal/service"
`
		f, err := parser.ParseFile(token.NewFileSet(), "internal/store/bad.go", bad, 0)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		got := checkLayeringFile("internal/store/bad.go", f)
		if len(got) == 0 {
			t.Fatal("expected layering DAG violation for store -> service, got none")
		}
	})
}

// TestLoopbackOnlyBinding enforces that production net.Listen(tcp) calls and
// Mihomo controller/listener configs bind exclusively to 127.0.0.1.
func TestLoopbackOnlyBinding(t *testing.T) {
	root := repoRoot(t)
	fset := token.NewFileSet()

	for _, path := range collectProdGoFiles(t, root) {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatalf("rel %s: %v", path, err)
		}
		relSlash := filepath.ToSlash(rel)
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Errorf("parse %s: %v", relSlash, err)
			continue
		}
		for _, e := range checkLoopbackOnlyFile(relSlash, file) {
			t.Error(e)
		}
	}

	t.Run("negative_loopback_only", func(t *testing.T) {
		bad := `package mihomo
import "net"
func f() {
	_, _ = net.Listen("tcp", ":8080")
	_ = "external-controller: 0.0.0.0:9090\nlisten: 0.0.0.0"
}
`
		f, err := parser.ParseFile(token.NewFileSet(), "internal/mihomo/bad.go", bad, 0)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		got := checkLoopbackOnlyFile("internal/mihomo/bad.go", f)
		if len(got) < 2 {
			t.Fatalf("expected >=2 loopback violations, got %v", got)
		}
	})
}

// TestGoTestsUseTempDir enforces that no *_test.go file calls os.MkdirTemp
// (tests must use t.TempDir() so temporary files never leak).
func TestGoTestsUseTempDir(t *testing.T) {
	root := repoRoot(t)
	fset := token.NewFileSet()

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "frontend" || name == "build" || name == "bin" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Errorf("parse %s: %v", relSlash, err)
			return nil
		}
		for _, e := range checkNoMkdirTempFile(relSlash, file) {
			t.Error(e)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk repo for *_test.go: %v", err)
	}

	t.Run("negative_no_mkdir_temp", func(t *testing.T) {
		bad := `package sample_test
import "os"
func f() { _, _ = os.MkdirTemp("", "leak-*") }
`
		f, err := parser.ParseFile(token.NewFileSet(), "internal/sample/bad_test.go", bad, 0)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		got := checkNoMkdirTempFile("internal/sample/bad_test.go", f)
		if len(got) == 0 {
			t.Fatal("expected os.MkdirTemp violation, got none")
		}
	})
}

// TestMigrationsSequentialNaming enforces that every file in
// internal/database/migrations/ follows NNNN_description.sql with strict
// sequential numbering starting at 0001.
func TestMigrationsSequentialNaming(t *testing.T) {
	root := repoRoot(t)
	migDir := filepath.Join(root, "internal", "database", "migrations")
	entries, err := os.ReadDir(migDir)
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}

	re := regexp.MustCompile(`^(\d{4})_[a-z0-9_]+\.sql$`)
	var nums []int
	for _, e := range entries {
		if e.IsDir() {
			t.Errorf("unexpected subdirectory in migrations/: %s", e.Name())
			continue
		}
		m := re.FindStringSubmatch(e.Name())
		if m == nil {
			t.Errorf("migration %q does not match NNNN_description.sql", e.Name())
			continue
		}
		n, err := strconv.Atoi(m[1])
		if err != nil {
			t.Errorf("parse migration number %q: %v", e.Name(), err)
			continue
		}
		nums = append(nums, n)
	}

	if len(nums) == 0 {
		t.Fatal("no migrations found")
	}
	sort.Ints(nums)
	for i, n := range nums {
		want := i + 1
		if n != want {
			t.Errorf("migration numbering gap/duplicate: index %d has %04d, want %04d", i, n, want)
		}
	}
}

// TestFrontendTestsRegisteredInPackageJSON enforces that every test file in
// frontend/tests/ is executed by frontend/package.json's "test" script.
func TestFrontendTestsRegisteredInPackageJSON(t *testing.T) {
	root := repoRoot(t)
	pkgBytes, err := os.ReadFile(filepath.Join(root, "frontend", "package.json"))
	if err != nil {
		t.Fatalf("read frontend/package.json: %v", err)
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(pkgBytes, &pkg); err != nil {
		t.Fatalf("parse frontend/package.json: %v", err)
	}
	testScript := pkg.Scripts["test"]
	if testScript == "" {
		t.Fatal("frontend/package.json missing scripts.test")
	}

	testsRoot := filepath.Join(root, "frontend", "tests")
	err = filepath.WalkDir(testsRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if !strings.Contains(name, ".test.") {
			return nil
		}
		rel, err := filepath.Rel(filepath.Join(root, "frontend"), path)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if strings.HasPrefix(relSlash, "tests/ui/") && strings.HasSuffix(relSlash, ".test.tsx") {
			if !strings.Contains(testScript, "tests/ui/*.test.tsx") && !strings.Contains(testScript, relSlash) {
				t.Errorf("UI test %s is not covered by frontend/package.json scripts.test", relSlash)
			}
			return nil
		}
		if !strings.Contains(testScript, relSlash) {
			t.Errorf("frontend test %s is missing from frontend/package.json scripts.test", relSlash)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk frontend/tests: %v", err)
	}
}

var (
	hexColorRe       = regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	funcColorRe      = regexp.MustCompile(`\b(?:rgba?|hsla?)\s*\(`)
	twPaletteColorRe = regexp.MustCompile(`\b(?:bg|text|border|ring|outline|fill|stroke|from|to|via|accent|decoration|divide|placeholder)-(?:(?:slate|gray|zinc|neutral|stone|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose)-(?:50|[1-9]00|950)|white|black)\b`)
)

func checkFrontendColorsContent(relSlash, content string) []string {
	var errs []string
	lines := strings.Split(content, "\n")
	for idx, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") {
			continue
		}
		if m := hexColorRe.FindString(line); m != "" {
			errs = append(errs, relSlash+":"+strconv.Itoa(idx+1)+": hardcoded hex color "+strconv.Quote(m)+" (use CSS variables from index.css)")
		}
		if m := funcColorRe.FindString(line); m != "" {
			errs = append(errs, relSlash+":"+strconv.Itoa(idx+1)+": hardcoded CSS color function "+strconv.Quote(m)+" (use CSS variables from index.css)")
		}
		if m := twPaletteColorRe.FindString(line); m != "" {
			errs = append(errs, relSlash+":"+strconv.Itoa(idx+1)+": bare Tailwind palette class "+strconv.Quote(m)+" (use CSS variables from index.css)")
		}
	}
	return errs
}

// TestFrontendNoHardcodedHexColors enforces that frontend/src/**/*.{ts,tsx}
// uses CSS design tokens from index.css rather than hardcoded hex colors,
// rgb()/rgba()/hsl()/hsla() literals, or bare Tailwind palette classes.
func TestFrontendNoHardcodedHexColors(t *testing.T) {
	root := repoRoot(t)
	srcDir := filepath.Join(root, "frontend", "src")

	err := filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || (!strings.HasSuffix(path, ".tsx") && !strings.HasSuffix(path, ".ts")) {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		for _, e := range checkFrontendColorsContent(filepath.ToSlash(rel), string(content)) {
			t.Error(e)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk frontend/src: %v", err)
	}

	t.Run("negative_hardcoded_colors", func(t *testing.T) {
		bad := `export function Bad() {
  return <div className="bg-red-500 text-blue-600 border-gray-300" style={{ color: "#ff0000", background: "rgba(0,0,0,0.5)", borderColor: "hsl(120, 50%, 50%)" }} />;
}`
		got := checkFrontendColorsContent("frontend/src/Bad.tsx", bad)
		if len(got) < 3 {
			t.Fatalf("expected hex + css func + tailwind palette violations, got %v", got)
		}
	})
}

var (
	blockCommentRe = regexp.MustCompile(`(?s)/\*.*?\*/`)
	lineCommentRe  = regexp.MustCompile(`(?m)(?:^|[ \t])//[^\n]*`)
	uiAttrRe       = regexp.MustCompile(`\b(?:title|placeholder|aria-label)\s*=\s*"([^"]*)"`)
	jsxLeafTextRe  = regexp.MustCompile(`(?:<[A-Za-z][A-Za-z0-9.]*(?:\s[^<>]*?)?>)>?([^<>{}]+)</[A-Za-z][A-Za-z0-9.]*>`)
	urlLiteralRe   = regexp.MustCompile(`https?://\S+`)
	englishWordRe  = regexp.MustCompile(`[A-Za-z][A-Za-z0-9-]*`)

	uiTechAllowlist = map[string]bool{
		"debrowser": true,
		"de":        true,
		"browser":   true,
		"mihomo":    true,
		"clash":     true,
		"cdp":       true,
		"profile":   true,
		"url":       true,
		"zip":       true,
		"yaml":      true,
		"sha-256":   true,
		"webview2":  true,
		"jsonl":     true,
		"sqlite":    true,
		"http":      true,
		"https":     true,
		"socks5":    true,
		"mb":        true,
		"kb":        true,
		"gb":        true,
		"p-1":       true,
		"p-2":       true,
		"p-3":       true,
		"esc":       true,
		"enter":     true,
		"id":        true,
	}
)

func checkUITextSegment(relSlash, kind, seg string) []string {
	cleaned := urlLiteralRe.ReplaceAllString(seg, " ")
	var errs []string
	for _, w := range englishWordRe.FindAllString(cleaned, -1) {
		if !uiTechAllowlist[strings.ToLower(w)] {
			errs = append(errs, relSlash+": non-Chinese UI "+kind+" contains disallowed English word "+strconv.Quote(w)+" in "+strconv.Quote(strings.TrimSpace(seg)))
		}
	}
	return errs
}

func checkFrontendChineseUIContent(relSlash, content string) []string {
	noComments := lineCommentRe.ReplaceAllString(blockCommentRe.ReplaceAllString(content, ""), "")
	var errs []string
	for _, m := range uiAttrRe.FindAllStringSubmatch(noComments, -1) {
		errs = append(errs, checkUITextSegment(relSlash, "attribute", m[1])...)
	}
	for _, m := range jsxLeafTextRe.FindAllStringSubmatch(noComments, -1) {
		seg := strings.TrimSpace(m[1])
		if seg == "" {
			continue
		}
		errs = append(errs, checkUITextSegment(relSlash, "JSX text", seg)...)
	}
	return errs
}

// TestFrontendSimplifiedChineseOnly enforces that user-facing JSX text nodes
// and visible attributes (title, placeholder, aria-label) in frontend/src/**/*.tsx
// are Simplified Chinese, allowing only a minimal technical term allowlist.
func TestFrontendSimplifiedChineseOnly(t *testing.T) {
	root := repoRoot(t)
	srcDir := filepath.Join(root, "frontend", "src")

	err := filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".tsx") {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		for _, e := range checkFrontendChineseUIContent(filepath.ToSlash(rel), string(content)) {
			t.Error(e)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk frontend/src: %v", err)
	}

	t.Run("negative_english_ui_text", func(t *testing.T) {
		bad := `export function Bad() {
  return (
    <div>
      <button title="Delete item">Confirm Delete</button>
      <input placeholder="Enter name" aria-label="Close modal" />
    </div>
  );
}`
		got := checkFrontendChineseUIContent("frontend/src/Bad.tsx", bad)
		if len(got) < 4 {
			t.Fatalf("expected English JSX text + attr violations, got %v", got)
		}
		good := `export function Good() {
  return <button title="导出 ZIP">导出 ZIP（含 SHA-256）</button>;
}`
		if gotGood := checkFrontendChineseUIContent("frontend/src/Good.tsx", good); len(gotGood) != 0 {
			t.Fatalf("expected allowlisted technical terms to pass, got %v", gotGood)
		}
	})
}

func checkVersionConsistency(root string) []string {
	var errs []string
	read := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			errs = append(errs, "read "+rel+": "+err.Error())
			return ""
		}
		return string(b)
	}

	// 1. internal/version/version.go
	verGo := read("internal/version/version.go")
	mGo := regexp.MustCompile(`const\s+Version\s*=\s*"([^"]+)"`).FindStringSubmatch(verGo)
	if mGo == nil {
		errs = append(errs, "internal/version/version.go: could not find const Version")
		return errs
	}
	want := mGo[1]

	// 2. frontend/package.json
	pkgRaw := read("frontend/package.json")
	var pkg struct {
		Version string `json:"version"`
	}
	if pkgRaw != "" {
		if err := json.Unmarshal([]byte(pkgRaw), &pkg); err != nil {
			errs = append(errs, "parse frontend/package.json: "+err.Error())
		} else if pkg.Version != want {
			errs = append(errs, "frontend/package.json version "+strconv.Quote(pkg.Version)+" != internal/version "+strconv.Quote(want))
		}
	}

	// 3. build/config.yml (info.version)
	cfgYml := read("build/config.yml")
	if cfgYml != "" {
		mCfg := regexp.MustCompile(`(?m)^\s+version:\s*"([^"]+)"`).FindStringSubmatch(cfgYml)
		if mCfg == nil {
			errs = append(errs, "build/config.yml: could not find indented info.version")
		} else if mCfg[1] != want {
			errs = append(errs, "build/config.yml version "+strconv.Quote(mCfg[1])+" != internal/version "+strconv.Quote(want))
		}
	}

	// 4. build/windows/info.json
	infoRaw := read("build/windows/info.json")
	if infoRaw != "" {
		var info struct {
			Fixed struct {
				FileVersion string `json:"file_version"`
			} `json:"fixed"`
			Info map[string]struct {
				ProductVersion string `json:"ProductVersion"`
			} `json:"info"`
		}
		if err := json.Unmarshal([]byte(infoRaw), &info); err != nil {
			errs = append(errs, "parse build/windows/info.json: "+err.Error())
		} else {
			if info.Fixed.FileVersion != want {
				errs = append(errs, "build/windows/info.json fixed.file_version "+strconv.Quote(info.Fixed.FileVersion)+" != "+strconv.Quote(want))
			}
			for locale, block := range info.Info {
				if block.ProductVersion != want {
					errs = append(errs, "build/windows/info.json info."+locale+".ProductVersion "+strconv.Quote(block.ProductVersion)+" != "+strconv.Quote(want))
				}
			}
		}
	}

	// 5. build/windows/wails.exe.manifest
	manifest := read("build/windows/wails.exe.manifest")
	if manifest != "" {
		mMan := regexp.MustCompile(`name="com\.debrowser\.app"\s+version="([^"]+)"`).FindStringSubmatch(manifest)
		if mMan == nil {
			errs = append(errs, "build/windows/wails.exe.manifest: could not find com.debrowser.app version")
		} else if mMan[1] != want {
			errs = append(errs, "build/windows/wails.exe.manifest version "+strconv.Quote(mMan[1])+" != "+strconv.Quote(want))
		}
	}

	return errs
}

// TestVersionConsistency enforces that the application version stays identical
// across internal/version/version.go, frontend/package.json, build/config.yml,
// build/windows/info.json, and build/windows/wails.exe.manifest.
func TestVersionConsistency(t *testing.T) {
	root := repoRoot(t)
	for _, e := range checkVersionConsistency(root) {
		t.Error(e)
	}

	t.Run("negative_version_drift", func(t *testing.T) {
		tmp := t.TempDir()
		write := func(rel, body string) {
			full := filepath.Join(tmp, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
				t.Fatalf("write: %v", err)
			}
		}
		write("internal/version/version.go", "package version\nconst Version = \"0.1.0\"\n")
		write("frontend/package.json", `{"version":"0.2.0"}`)
		write("build/config.yml", "version: '3'\ninfo:\n  version: \"0.1.0\"\n")
		write("build/windows/info.json", `{"fixed":{"file_version":"0.1.0"},"info":{"0409":{"ProductVersion":"0.3.0"}}}`)
		write("build/windows/wails.exe.manifest", `<assemblyIdentity type="win32" name="com.debrowser.app" version="0.1.0" processorArchitecture="*"/>`)

		got := checkVersionConsistency(tmp)
		if len(got) < 2 {
			t.Fatalf("expected >=2 version drift violations, got %v", got)
		}
	})
}

func checkMarkdownLinksResolve(root string) []string {
	docFiles := []string{
		"README.md",
		"AGENTS.md",
		"CHANGELOG.md",
	}
	if entries, err := os.ReadDir(filepath.Join(root, "docs")); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
				docFiles = append(docFiles, "docs/"+e.Name())
			}
		}
	}
	linkRe := regexp.MustCompile(`\[[^\]]+\]\(([^)]+)\)`)

	var errs []string
	for _, relDoc := range docFiles {
		absDoc := filepath.Join(root, filepath.FromSlash(relDoc))
		data, err := os.ReadFile(absDoc)
		if err != nil {
			errs = append(errs, "read "+relDoc+": "+err.Error())
			continue
		}
		docDir := filepath.Dir(absDoc)
		for _, m := range linkRe.FindAllStringSubmatch(string(data), -1) {
			target := strings.TrimSpace(m[1])
			if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") || strings.HasPrefix(target, "#") {
				continue
			}
			clean := strings.SplitN(target, "#", 2)[0]
			if clean == "" {
				continue
			}
			resolved := filepath.Join(docDir, filepath.FromSlash(clean))
			if _, err := os.Stat(resolved); err != nil {
				errs = append(errs, relDoc+": broken relative link "+strconv.Quote(target)+" (resolved "+resolved+")")
			}
		}
	}
	return errs
}

// TestMarkdownLinksResolve verifies every relative markdown link across
// root docs and all docs/*.md files points to an existing file in the repo.
func TestMarkdownLinksResolve(t *testing.T) {
	root := repoRoot(t)
	for _, e := range checkMarkdownLinksResolve(root) {
		t.Error(e)
	}

	t.Run("negative_broken_markdown_link", func(t *testing.T) {
		tmp := t.TempDir()
		write := func(rel, body string) {
			full := filepath.Join(tmp, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
				t.Fatalf("write: %v", err)
			}
		}
		write("README.md", "# Readme\n")
		write("AGENTS.md", "# Agents\n")
		write("CHANGELOG.md", "# Changelog\n")
		write("docs/sample.md", "See [missing](DOES_NOT_EXIST.md)\n")

		got := checkMarkdownLinksResolve(tmp)
		if len(got) == 0 {
			t.Fatal("expected broken relative link violation in docs/sample.md, got none")
		}
	})
}

func checkDatabaseDocListsMigrations(root string) []string {
	var errs []string
	dbDoc, err := os.ReadFile(filepath.Join(root, "docs", "DATABASE.md"))
	if err != nil {
		return []string{"read docs/DATABASE.md: " + err.Error()}
	}
	docText := string(dbDoc)

	entries, err := os.ReadDir(filepath.Join(root, "internal", "database", "migrations"))
	if err != nil {
		return []string{"read internal/database/migrations: " + err.Error()}
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		if !strings.Contains(docText, e.Name()) {
			errs = append(errs, "docs/DATABASE.md does not mention migration "+e.Name())
		}
	}
	return errs
}

// TestDatabaseDocListsMigrations verifies every SQL migration file under
// internal/database/migrations/ is documented in docs/DATABASE.md so schema
// docs never silently drift behind append-only migrations.
func TestDatabaseDocListsMigrations(t *testing.T) {
	root := repoRoot(t)
	for _, e := range checkDatabaseDocListsMigrations(root) {
		t.Error(e)
	}

	t.Run("negative_missing_migration_doc", func(t *testing.T) {
		tmp := t.TempDir()
		write := func(rel, body string) {
			full := filepath.Join(tmp, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
				t.Fatalf("write: %v", err)
			}
		}
		write("docs/DATABASE.md", "# DB\n- 0001_baseline.sql\n")
		write("internal/database/migrations/0001_baseline.sql", "SELECT 1;")
		write("internal/database/migrations/0002_instance_notes.sql", "ALTER TABLE browser_instances ADD COLUMN notes TEXT NOT NULL DEFAULT '';")

		got := checkDatabaseDocListsMigrations(tmp)
		if len(got) == 0 {
			t.Fatal("expected missing migration doc violation for 0002_instance_notes.sql, got none")
		}
	})
}

// TestCIWorkflowMatchesAgentsDoc verifies .github/workflows/ci.yml stays
// aligned with AGENTS.md (branch model and section references).
func TestCIWorkflowMatchesAgentsDoc(t *testing.T) {
	root := repoRoot(t)
	ciBytes, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatalf("read ci.yml: %v", err)
	}
	ci := string(ciBytes)

	if m := regexp.MustCompile(`AGENTS\.md section \d+`).FindString(ci); m != "" {
		t.Errorf(".github/workflows/ci.yml cites stale %q (AGENTS.md has 3 sections; pre-commit commands live in docs/DEVELOPMENT.md)", m)
	}
	if regexp.MustCompile(`branches:\s*\[[^\]]*\bdevelop\b[^\]]*\]`).MatchString(ci) {
		t.Errorf(".github/workflows/ci.yml references stale 'develop' branch instead of [main, dev, test]")
	}
	if !regexp.MustCompile(`branches:\s*\[[^\]]*\btest\b[^\]]*\]`).MatchString(ci) {
		t.Errorf(".github/workflows/ci.yml push branches should include 'test' to match AGENTS.md branch workflow")
	}
}

// TestDevelopmentDocListsFrontendTests verifies every top-level frontend
// logic test file under frontend/tests/ is documented in docs/DEVELOPMENT.md
// so the guide never silently drifts behind frontend/package.json.
func TestDevelopmentDocListsFrontendTests(t *testing.T) {
	root := repoRoot(t)
	devDoc, err := os.ReadFile(filepath.Join(root, "docs", "DEVELOPMENT.md"))
	if err != nil {
		t.Fatalf("read docs/DEVELOPMENT.md: %v", err)
	}
	docText := string(devDoc)

	entries, err := os.ReadDir(filepath.Join(root, "frontend", "tests"))
	if err != nil {
		t.Fatalf("read frontend/tests: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.Contains(e.Name(), ".test.") {
			continue
		}
		rel := "tests/" + e.Name()
		if !strings.Contains(docText, rel) {
			t.Errorf("docs/DEVELOPMENT.md does not mention frontend test %s", rel)
		}
	}
}
