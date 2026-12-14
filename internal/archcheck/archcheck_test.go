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

// TestArchitectureLayering enforces:
//  1. internal/model imports no internal/* packages.
//  2. internal/service does not import database/sql or modernc.org/sqlite.
//  3. No production Go code calls os.UserConfigDir / os.UserCacheDir or
//     reads APPDATA / LOCALAPPDATA (portable-only invariant).
//  4. Portable root filenames ("debrowser.db", "settings.json", "webview2-data")
//     are only constructed in internal/paths.
func TestArchitectureLayering(t *testing.T) {
	root := repoRoot(t)
	internalDir := filepath.Join(root, "internal")

	fset := token.NewFileSet()
	err := filepath.WalkDir(internalDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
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

		// 1 & 2: Import checks
		for _, imp := range file.Imports {
			impPath := strings.Trim(imp.Path.Value, `"`)
			if strings.HasPrefix(relSlash, "internal/model/") {
				if strings.Contains(impPath, "DeBrowser/internal/") {
					t.Errorf("%s: internal/model must not import internal package %q", relSlash, impPath)
				}
			}
			if strings.HasPrefix(relSlash, "internal/service/") {
				if impPath == "database/sql" || strings.HasPrefix(impPath, "modernc.org/sqlite") {
					t.Errorf("%s: internal/service must not import %q (SQL belongs in internal/store)", relSlash, impPath)
				}
			}
		}

		// 3 & 4: AST checks for portable boundary & internal/paths ownership
		inPaths := strings.HasPrefix(relSlash, "internal/paths/")
		ast.Inspect(file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
					if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == "os" {
						switch sel.Sel.Name {
						case "UserConfigDir", "UserCacheDir":
							t.Errorf("%s: forbidden call os.%s (portable-only invariant)", relSlash, sel.Sel.Name)
						case "Getenv", "LookupEnv":
							if len(node.Args) > 0 {
								if lit, ok := node.Args[0].(*ast.BasicLit); ok {
									envName := strings.ToUpper(strings.Trim(lit.Value, "`\""))
									if envName == "APPDATA" || envName == "LOCALAPPDATA" {
										t.Errorf("%s: forbidden %s lookup (portable-only invariant)", relSlash, envName)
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
						t.Errorf("%s: hardcoded portable path literal %q outside internal/paths", relSlash, val)
					}
				}
			}
			return true
		})

		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/: %v", err)
	}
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

// TestFrontendNoHardcodedHexColors enforces that frontend/src/**/*.{ts,tsx}
// uses CSS design tokens from index.css rather than hardcoded hex colors.
func TestFrontendNoHardcodedHexColors(t *testing.T) {
	root := repoRoot(t)
	srcDir := filepath.Join(root, "frontend", "src")
	hexRe := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)

	err := filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".tsx") && !strings.HasSuffix(path, ".ts") {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		lines := strings.Split(string(content), "\n")
		for idx, line := range lines {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") {
				continue
			}
			if m := hexRe.FindString(line); m != "" {
				t.Errorf("%s:%d: hardcoded hex color %q found (use CSS variables from index.css)", filepath.ToSlash(rel), idx+1, m)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk frontend/src: %v", err)
	}
}

// TestFrontendSimplifiedChineseOnly mirrors the CI English UI string gate.
func TestFrontendSimplifiedChineseOnly(t *testing.T) {
	root := repoRoot(t)
	srcDir := filepath.Join(root, "frontend", "src")
	forbidden := []string{
		"Backend status",
		"Coming in later stages",
		"PLANNED MODULE",
		"LOCAL-FIRST DESKTOP",
		"Refresh status",
		"Toggle console",
		"No messages yet",
		"Multi-profile browser manager",
		"Project foundation is running",
		"What Stage 1 includes",
		"Browser Instances",
		"Backup & Recovery",
	}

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
		text := string(content)
		rel, _ := filepath.Rel(root, path)
		for _, bad := range forbidden {
			if strings.Contains(text, bad) {
				t.Errorf("%s: forbidden English UI string %q found", filepath.ToSlash(rel), bad)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk frontend/src: %v", err)
	}
}

// TestMarkdownLinksResolve verifies every relative markdown link across
// project docs points to an existing file in the repository.
func TestMarkdownLinksResolve(t *testing.T) {
	root := repoRoot(t)
	docFiles := []string{
		"README.md",
		"AGENTS.md",
		"CHANGELOG.md",
		"docs/ARCHITECTURE.md",
		"docs/DATABASE.md",
		"docs/DEVELOPMENT.md",
	}
	linkRe := regexp.MustCompile(`\[[^\]]+\]\(([^)]+)\)`)

	for _, relDoc := range docFiles {
		absDoc := filepath.Join(root, filepath.FromSlash(relDoc))
		data, err := os.ReadFile(absDoc)
		if err != nil {
			t.Errorf("read %s: %v", relDoc, err)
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
				t.Errorf("%s: broken relative link %q (resolved %s)", relDoc, target, resolved)
			}
		}
	}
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
		t.Errorf(".github/workflows/ci.yml cites stale %q (AGENTS.md has 4 sections; pre-commit checks are in section 3)", m)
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
