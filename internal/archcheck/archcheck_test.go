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

var sensitiveFieldNameRe = regexp.MustCompile(`(?i)(secret|password|token|subscriptionurl|configjson|cookie|privatekey|apikey|authkey|credential|passphrase|bearer)`)

func checkSecretModelFieldsDir(root string) []string {
	modelDir := filepath.Join(root, "internal", "model")
	entries, err := os.ReadDir(modelDir)
	if err != nil {
		return []string{"read internal/model: " + err.Error()}
	}

	requiredHidden := map[string][]string{
		"ProxySource": {"SubscriptionURL", "FileName"},
		"ProxyNode":   {"ConfigJSON"},
	}
	foundFields := make(map[string]map[string]string) // structName -> fieldName -> jsonTag

	fset := token.NewFileSet()
	structCount := 0
	var errs []string

	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		path := filepath.Join(modelDir, e.Name())
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			errs = append(errs, "parse internal/model/"+e.Name()+": "+err.Error())
			continue
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok || st.Fields == nil {
					continue
				}
				structCount++
				structName := ts.Name.Name
				if foundFields[structName] == nil {
					foundFields[structName] = make(map[string]string)
				}
				for _, field := range st.Fields.List {
					var jsonTag string
					if field.Tag != nil {
						if unquoted, err := strconv.Unquote(field.Tag.Value); err == nil {
							jsonTag = reflect.StructTag(unquoted).Get("json")
						}
					}
					for _, name := range field.Names {
						foundFields[structName][name.Name] = jsonTag
						if sensitiveFieldNameRe.MatchString(name.Name) && jsonTag != "-" {
							errs = append(errs, "internal/model/"+e.Name()+": sensitive field "+structName+"."+name.Name+" must have json:\"-\", got json:"+strconv.Quote(jsonTag))
						}
					}
				}
			}
		}
	}

	if structCount == 0 {
		errs = append(errs, "internal/model: no structs discovered via AST scan")
		return errs
	}

	structNames := make([]string, 0, len(requiredHidden))
	for s := range requiredHidden {
		structNames = append(structNames, s)
	}
	sort.Strings(structNames)
	for _, structName := range structNames {
		fmap, ok := foundFields[structName]
		if !ok {
			errs = append(errs, "internal/model: required struct "+structName+" not found")
			continue
		}
		for _, fieldName := range requiredHidden[structName] {
			tag, ok := fmap[fieldName]
			if !ok {
				errs = append(errs, "internal/model: required field "+structName+"."+fieldName+" not found")
				continue
			}
			if tag != "-" {
				errs = append(errs, "internal/model: "+structName+"."+fieldName+" must have json:\"-\", got json:"+strconv.Quote(tag))
			}
		}
	}

	return errs
}

// TestSecretModelFieldsHiddenFromJSON enforces via Go AST scanning that all
// secret/sensitive fields across every struct in internal/model/*.go carry
// json:"-" so they are never serialized to frontend bindings or JSON logs.
func TestSecretModelFieldsHiddenFromJSON(t *testing.T) {
	root := repoRoot(t)
	for _, e := range checkSecretModelFieldsDir(root) {
		t.Error(e)
	}

	t.Run("negative_exposed_secret_field", func(t *testing.T) {
		tmp := t.TempDir()
		modelDir := filepath.Join(tmp, "internal", "model")
		if err := os.MkdirAll(modelDir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		bad := `package model

type ProxySource struct {
	SubscriptionURL string ` + "`json:\"-\"`" + `
	FileName        string ` + "`json:\"fileName\"`" + `
}

type ProxyNode struct {
	ConfigJSON string ` + "`json:\"-\"`" + `
}

type NewAuthModel struct {
	AccessToken string ` + "`json:\"accessToken\"`" + `
	Password    string
}
`
		if err := os.WriteFile(filepath.Join(modelDir, "model.go"), []byte(bad), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		got := checkSecretModelFieldsDir(tmp)
		if len(got) < 3 {
			t.Fatalf("expected >=3 exposed secret field violations (FileName, AccessToken, Password), got %d: %v", len(got), got)
		}
	})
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

// nonLowerLayerPackages lists the only internal/* directories that sit outside
// the lower-layer set: upper layers (app, service), test-only guards (archcheck),
// and pure data models (model, which has an even stricter zero-internal-import rule).
// Every other directory under internal/ is auto-discovered as a lower-layer package.
var nonLowerLayerPackages = map[string]bool{
	"app":       true,
	"service":   true,
	"archcheck": true,
	"model":     true,
}

func discoverLowerLayerPackages(root string) (map[string]bool, error) {
	entries, err := os.ReadDir(filepath.Join(root, "internal"))
	if err != nil {
		return nil, err
	}
	pkgs := make(map[string]bool)
	for _, e := range entries {
		if e.IsDir() && !nonLowerLayerPackages[e.Name()] {
			pkgs[e.Name()] = true
		}
	}
	return pkgs, nil
}

func checkLayeringFile(relSlash string, file *ast.File, lowerLayer map[string]bool) []string {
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
		if lowerLayer[pkgDir] {
			if strings.HasSuffix(impPath, "/internal/service") || strings.Contains(impPath, "/internal/service/") ||
				strings.HasSuffix(impPath, "/internal/app") || strings.Contains(impPath, "/internal/app/") {
				errs = append(errs, relSlash+": lower-layer package internal/"+pkgDir+" must not import "+strconv.Quote(impPath))
			}
		}
	}
	return errs
}

func checkServiceBoundaryFile(relSlash string, file *ast.File) []string {
	if !strings.HasPrefix(relSlash, "internal/service/") {
		return nil
	}
	var errs []string
	for _, imp := range file.Imports {
		impPath := strings.Trim(imp.Path.Value, `"`)
		if strings.HasSuffix(impPath, "/internal/app") || strings.Contains(impPath, "/internal/app/") {
			errs = append(errs, relSlash+": internal/service 禁止反向依赖 internal/app ("+strconv.Quote(impPath)+")")
		}
		if strings.HasPrefix(impPath, "github.com/wailsapp/wails") {
			errs = append(errs, relSlash+": internal/service 禁止直接依赖 Wails 运行时包 "+strconv.Quote(impPath)+"（Wails 绑定与窗口/事件胶水层属于 internal/app）")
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

var allowLANTrueRe = regexp.MustCompile(`allow-lan:\s*true`)

func checkLoopbackOnlyFile(relSlash string, file *ast.File) []string {
	var errs []string
	netAliases := map[string]bool{"net": true}
	httpAliases := map[string]bool{"http": true}
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		alias := ""
		if imp.Name != nil && imp.Name.Name != "_" && imp.Name.Name != "." {
			alias = imp.Name.Name
		}
		switch path {
		case "net":
			if alias != "" {
				netAliases[alias] = true
			}
		case "net/http":
			if alias != "" {
				httpAliases[alias] = true
			}
		}
	}
	checkAddrArg := func(api string, arg ast.Expr) {
		if bin, ok := arg.(*ast.BinaryExpr); ok && bin.Op == token.ADD {
			if lhs, ok := bin.X.(*ast.BasicLit); ok && lhs.Kind == token.STRING && strings.Trim(lhs.Value, "`\"") == "127.0.0.1:" {
				if call, ok := bin.Y.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "strconv" && sel.Sel.Name == "Itoa" {
							return
						}
					}
				}
			}
		}
		addrLit, ok := arg.(*ast.BasicLit)
		if !ok || addrLit.Kind != token.STRING {
			errs = append(errs, relSlash+": "+api+" must bind explicit 127.0.0.1 literal")
			return
		}
		addr := strings.Trim(addrLit.Value, "`\"")
		if !strings.HasPrefix(addr, "127.0.0.1:") {
			errs = append(errs, relSlash+": "+api+"("+strconv.Quote(addr)+") must bind 127.0.0.1 only")
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				if ident, ok := sel.X.(*ast.Ident); ok && netAliases[ident.Name] {
					switch {
					case sel.Sel.Name == "Listen" && len(node.Args) >= 2:
						if netLit, ok := node.Args[0].(*ast.BasicLit); ok && netLit.Kind == token.STRING {
							network := strings.Trim(netLit.Value, "`\"")
							if strings.HasPrefix(network, "tcp") {
								checkAddrArg("net.Listen("+strconv.Quote(network)+", ...)", node.Args[1])
							}
						}
					case sel.Sel.Name == "ListenTCP":
						errs = append(errs, relSlash+": net.ListenTCP is forbidden; use net.Listen(\"tcp\", \"127.0.0.1:...\")")
					}
				}
				if ident, ok := sel.X.(*ast.Ident); ok && httpAliases[ident.Name] && (sel.Sel.Name == "ListenAndServe" || sel.Sel.Name == "ListenAndServeTLS") && len(node.Args) >= 1 {
					checkAddrArg("http."+sel.Sel.Name, node.Args[0])
				}
				if sel.Sel.Name == "Listen" && len(node.Args) >= 3 {
					if netLit, ok := node.Args[1].(*ast.BasicLit); ok && netLit.Kind == token.STRING {
						network := strings.Trim(netLit.Value, "`\"")
						if strings.HasPrefix(network, "tcp") {
							checkAddrArg("ListenConfig.Listen("+strconv.Quote(network)+", ...)", node.Args[2])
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
				if allowLANTrueRe.MatchString(lower) || strings.Contains(lower, "0.0.0.0") || strings.Contains(lower, "[::]:") {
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
//     internal/service imports no database/sql or sqlite; all auto-discovered
//     lower-layer packages under internal/ never import internal/service or
//     internal/app.
//  2. Portable boundary across both main*.go and internal/**/*.go: no
//     os.UserConfigDir/UserCacheDir/UserHomeDir, no APPDATA/LOCALAPPDATA,
//     and portable root filenames live exclusively in internal/paths.
func TestArchitectureLayering(t *testing.T) {
	root := repoRoot(t)
	lowerLayer, err := discoverLowerLayerPackages(root)
	if err != nil {
		t.Fatalf("discover lower-layer packages: %v", err)
	}
	if len(lowerLayer) == 0 {
		t.Fatal("expected >0 auto-discovered lower-layer packages under internal/")
	}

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
		for _, e := range checkLayeringFile(relSlash, file, lowerLayer) {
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
		tmp := t.TempDir()
		if err := os.MkdirAll(filepath.Join(tmp, "internal", "newlower"), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		discovered, err := discoverLowerLayerPackages(tmp)
		if err != nil {
			t.Fatalf("discover: %v", err)
		}
		if !discovered["newlower"] {
			t.Fatalf("expected newlower to be auto-discovered, got %v", discovered)
		}

		bad := `package newlower
import _ "github.com/KPP69/DeBrowser/internal/service"
`
		f, err := parser.ParseFile(token.NewFileSet(), "internal/newlower/bad.go", bad, 0)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		got := checkLayeringFile("internal/newlower/bad.go", f, discovered)
		if len(got) == 0 {
			t.Fatal("expected layering DAG violation for auto-discovered newlower -> service, got none")
		}
	})
}

// TestServiceLayerBoundary enforces that internal/service never reverse-depends
// on internal/app or directly imports Wails runtime packages.
func TestServiceLayerBoundary(t *testing.T) {
	root := repoRoot(t)
	fset := token.NewFileSet()

	for _, path := range collectProdGoFiles(t, root) {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatalf("rel %s: %v", path, err)
		}
		relSlash := filepath.ToSlash(rel)
		if !strings.HasPrefix(relSlash, "internal/service/") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Errorf("parse %s: %v", relSlash, err)
			continue
		}
		for _, e := range checkServiceBoundaryFile(relSlash, file) {
			t.Error(e)
		}
	}

	t.Run("negative_service_boundary", func(t *testing.T) {
		bad := `package service
import (
	_ "github.com/KPP69/DeBrowser/internal/app"
	_ "github.com/wailsapp/wails/v3/pkg/application"
)
`
		f, err := parser.ParseFile(token.NewFileSet(), "internal/service/bad.go", bad, 0)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		got := checkServiceBoundaryFile("internal/service/bad.go", f)
		if len(got) < 2 {
			t.Fatalf("expected >=2 service boundary violations (internal/app + wails runtime), got %d: %v", len(got), got)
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
		for _, tc := range []struct {
			name string
			src  string
		}{
			{"allow_lan_no_space", `package mihomo; var _ = "allow-lan:true"`},
			{"ipv6_wildcard", `package mihomo; var _ = "external-controller: [::]:9090"`},
			{"http_listen_and_serve", `package mihomo; import "net/http"; func g() { _ = http.ListenAndServe(":8080", nil) }`},
			{"net_listen_tcp", `package mihomo; import "net"; func g() { _, _ = net.ListenTCP("tcp", &net.TCPAddr{Port: 8080}) }`},
			{"listen_config_listen", `package mihomo; import ("context"; "net"); func g() { var lc net.ListenConfig; _, _ = lc.Listen(context.Background(), "tcp", ":8080") }`},
			{"aliased_net_listen", `package mihomo; import n "net"; func g() { _, _ = n.Listen("tcp", ":8080") }`},
		} {
			tf, err := parser.ParseFile(token.NewFileSet(), "internal/mihomo/"+tc.name+".go", tc.src, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", tc.name, err)
			}
			if errs := checkLoopbackOnlyFile("internal/mihomo/"+tc.name+".go", tf); len(errs) == 0 {
				t.Fatalf("expected loopback violation for %s, got none", tc.name)
			}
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

func checkMigrationsSequentialNaming(root string) []string {
	migDir := filepath.Join(root, "internal", "database", "migrations")
	entries, err := os.ReadDir(migDir)
	if err != nil {
		return []string{"read migrations dir: " + err.Error()}
	}

	re := regexp.MustCompile(`^(\d{4})_[a-z0-9_]+\.sql$`)
	var nums []int
	var errs []string
	for _, e := range entries {
		if e.IsDir() {
			errs = append(errs, "unexpected subdirectory in migrations/: "+e.Name())
			continue
		}
		m := re.FindStringSubmatch(e.Name())
		if m == nil {
			errs = append(errs, "migration "+strconv.Quote(e.Name())+" does not match NNNN_description.sql")
			continue
		}
		n, err := strconv.Atoi(m[1])
		if err != nil {
			errs = append(errs, "parse migration number "+strconv.Quote(e.Name())+": "+err.Error())
			continue
		}
		nums = append(nums, n)
	}

	if len(nums) == 0 {
		errs = append(errs, "no migrations found")
		return errs
	}
	sort.Ints(nums)
	for i, n := range nums {
		want := i + 1
		if n != want {
			errs = append(errs, "migration numbering gap/duplicate: index "+strconv.Itoa(i)+" has "+strconv.Itoa(n)+", want "+strconv.Itoa(want))
		}
	}
	return errs
}

// TestMigrationsSequentialNaming enforces that every file in
// internal/database/migrations/ follows NNNN_description.sql with strict
// sequential numbering starting at 0001.
func TestMigrationsSequentialNaming(t *testing.T) {
	root := repoRoot(t)
	for _, e := range checkMigrationsSequentialNaming(root) {
		t.Error(e)
	}

	t.Run("negative_migration_naming_and_gap", func(t *testing.T) {
		tmp := t.TempDir()
		migDir := filepath.Join(tmp, "internal", "database", "migrations")
		if err := os.MkdirAll(migDir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		for _, name := range []string{"0001_init.sql", "0003_gap.sql", "bad-name.sql"} {
			if err := os.WriteFile(filepath.Join(migDir, name), []byte("SELECT 1;"), 0o644); err != nil {
				t.Fatalf("write %s: %v", name, err)
			}
		}
		got := checkMigrationsSequentialNaming(tmp)
		if len(got) < 2 {
			t.Fatalf("expected >=2 migration violations (bad name + numbering gap), got %d: %v", len(got), got)
		}
	})
}

func checkFrontendTestsRegistered(root string) []string {
	pkgBytes, err := os.ReadFile(filepath.Join(root, "frontend", "package.json"))
	if err != nil {
		return []string{"read frontend/package.json: " + err.Error()}
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(pkgBytes, &pkg); err != nil {
		return []string{"parse frontend/package.json: " + err.Error()}
	}
	testScript := pkg.Scripts["test"]
	if testScript == "" {
		return []string{"frontend/package.json missing scripts.test"}
	}

	var errs []string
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
				errs = append(errs, "UI test "+relSlash+" is not covered by frontend/package.json scripts.test")
			}
			return nil
		}
		if !strings.Contains(testScript, relSlash) {
			errs = append(errs, "frontend test "+relSlash+" is missing from frontend/package.json scripts.test")
		}
		return nil
	})
	if err != nil {
		errs = append(errs, "walk frontend/tests: "+err.Error())
	}
	return errs
}

// TestFrontendTestsRegisteredInPackageJSON enforces that every test file in
// frontend/tests/ is executed by frontend/package.json's "test" script.
func TestFrontendTestsRegisteredInPackageJSON(t *testing.T) {
	root := repoRoot(t)
	for _, e := range checkFrontendTestsRegistered(root) {
		t.Error(e)
	}

	t.Run("negative_unregistered_frontend_test", func(t *testing.T) {
		tmp := t.TempDir()
		testsDir := filepath.Join(tmp, "frontend", "tests")
		if err := os.MkdirAll(testsDir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		pkgJSON := `{"scripts":{"test":"node --test tests/known.test.ts"}}`
		if err := os.WriteFile(filepath.Join(tmp, "frontend", "package.json"), []byte(pkgJSON), 0o644); err != nil {
			t.Fatalf("write package.json: %v", err)
		}
		for _, f := range []string{"known.test.ts", "orphan.test.ts"} {
			if err := os.WriteFile(filepath.Join(testsDir, f), []byte("// test\n"), 0o644); err != nil {
				t.Fatalf("write %s: %v", f, err)
			}
		}
		got := checkFrontendTestsRegistered(tmp)
		if len(got) == 0 {
			t.Fatal("expected unregistered frontend test violation for tests/orphan.test.ts, got none")
		}
	})
}

var (
	hexColorRe       = regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	funcColorRe      = regexp.MustCompile(`\b(?:rgba?|hsla?)\s*\(`)
	twPaletteColorRe = regexp.MustCompile(`\b(?:bg|text|border|ring|ring-offset|outline|fill|stroke|from|to|via|accent|decoration|divide|placeholder|shadow|caret)-(?:(?:slate|gray|zinc|neutral|stone|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose)-(?:50|[1-9]00|950)|white|black)\b`)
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
      <span>实例文件（Profiles）</span>
    </div>
  );
}`
		got := checkFrontendChineseUIContent("frontend/src/Bad.tsx", bad)
		if len(got) < 5 {
			t.Fatalf("expected English JSX text + attr + Profiles violations, got %v", got)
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

func checkCIWorkflowContent(ci string) []string {
	var errs []string
	if m := regexp.MustCompile(`AGENTS\.md section \d+`).FindString(ci); m != "" {
		errs = append(errs, ".github/workflows/ci.yml cites stale "+strconv.Quote(m)+" (AGENTS.md has 3 sections; pre-commit commands live in docs/DEVELOPMENT.md)")
	}
	if regexp.MustCompile(`branches:\s*\[[^\]]*\bdevelop\b[^\]]*\]`).MatchString(ci) {
		errs = append(errs, ".github/workflows/ci.yml references stale 'develop' branch instead of [main, dev, test]")
	}
	if !regexp.MustCompile(`branches:\s*\[[^\]]*(?:\btest\b|"\*\*"|'\*\*')[^\]]*\]`).MatchString(ci) {
		errs = append(errs, ".github/workflows/ci.yml push branches 必须覆盖 test 分支（如 [\"**\"] 或含 test），请更新触发配置")
	}
	return errs
}

// TestCIWorkflowMatchesAgentsDoc verifies .github/workflows/ci.yml stays
// aligned with AGENTS.md (branch model and section references).
func TestCIWorkflowMatchesAgentsDoc(t *testing.T) {
	root := repoRoot(t)
	ciBytes, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatalf("read ci.yml: %v", err)
	}
	for _, e := range checkCIWorkflowContent(string(ciBytes)) {
		t.Error(e)
	}

	t.Run("negative_stale_ci_workflow", func(t *testing.T) {
		bad := `# See AGENTS.md section 9
on:
  push:
    branches: [main, develop]
`
		got := checkCIWorkflowContent(bad)
		if len(got) < 3 {
			t.Fatalf("expected >=3 CI workflow violations (stale section ref, develop branch, missing test branch), got %d: %v", len(got), got)
		}
	})
}

func checkDevelopmentDocListsFrontendTests(root string) []string {
	devDoc, err := os.ReadFile(filepath.Join(root, "docs", "DEVELOPMENT.md"))
	if err != nil {
		return []string{"read docs/DEVELOPMENT.md: " + err.Error()}
	}
	docText := string(devDoc)

	entries, err := os.ReadDir(filepath.Join(root, "frontend", "tests"))
	if err != nil {
		return []string{"read frontend/tests: " + err.Error()}
	}
	var errs []string
	for _, e := range entries {
		if e.IsDir() || !strings.Contains(e.Name(), ".test.") {
			continue
		}
		rel := "tests/" + e.Name()
		if !strings.Contains(docText, rel) {
			errs = append(errs, "docs/DEVELOPMENT.md does not mention frontend test "+rel)
		}
	}
	return errs
}

// TestDevelopmentDocListsFrontendTests verifies every top-level frontend
// logic test file under frontend/tests/ is documented in docs/DEVELOPMENT.md
// so the guide never silently drifts behind frontend/package.json.
func TestDevelopmentDocListsFrontendTests(t *testing.T) {
	root := repoRoot(t)
	for _, e := range checkDevelopmentDocListsFrontendTests(root) {
		t.Error(e)
	}

	t.Run("negative_undocumented_frontend_test", func(t *testing.T) {
		tmp := t.TempDir()
		if err := os.MkdirAll(filepath.Join(tmp, "docs"), 0o755); err != nil {
			t.Fatalf("mkdir docs: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(tmp, "frontend", "tests"), 0o755); err != nil {
			t.Fatalf("mkdir tests: %v", err)
		}
		if err := os.WriteFile(filepath.Join(tmp, "docs", "DEVELOPMENT.md"), []byte("# Dev\n- tests/existing.test.ts\n"), 0o644); err != nil {
			t.Fatalf("write dev doc: %v", err)
		}
		for _, f := range []string{"existing.test.ts", "undocumented.test.ts"} {
			if err := os.WriteFile(filepath.Join(tmp, "frontend", "tests", f), []byte("// test\n"), 0o644); err != nil {
				t.Fatalf("write %s: %v", f, err)
			}
		}
		got := checkDevelopmentDocListsFrontendTests(tmp)
		if len(got) == 0 {
			t.Fatal("expected undocumented frontend test violation for tests/undocumented.test.ts, got none")
		}
	})
}

var bareGoAllowlist = map[string]bool{
	"internal/lifecycle/lifecycle.go": true,
}

func checkNoBareGoFile(relSlash string, fset *token.FileSet, file *ast.File) []string {
	if bareGoAllowlist[relSlash] {
		return nil
	}
	var errs []string
	ast.Inspect(file, func(n ast.Node) bool {
		stmt, ok := n.(*ast.GoStmt)
		if !ok {
			return true
		}
		line := fset.Position(stmt.Go).Line
		errs = append(errs, relSlash+":"+strconv.Itoa(line)+": 生产代码禁止使用裸 go 语句，请改用 lifecycle.SafeGo 包裹后台协程以捕获 panic 并记录堆栈")
		return true
	})
	return errs
}

// TestGoProdNoBareGoroutines enforces that all production Go goroutines are
// launched via lifecycle.SafeGo (with only internal/lifecycle/lifecycle.go whitelisted).
func TestGoProdNoBareGoroutines(t *testing.T) {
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
		for _, e := range checkNoBareGoFile(relSlash, fset, file) {
			t.Error(e)
		}
	}

	t.Run("negative_bare_go_statement", func(t *testing.T) {
		bad := "package service\nfunc f() { go func() {}() }\n"
		fsBad := token.NewFileSet()
		f, err := parser.ParseFile(fsBad, "internal/service/bad.go", bad, 0)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if got := checkNoBareGoFile("internal/service/bad.go", fsBad, f); len(got) == 0 {
			t.Fatal("expected bare go violation in internal/service/bad.go, got none")
		}
		if got := checkNoBareGoFile("internal/lifecycle/lifecycle.go", fsBad, f); len(got) != 0 {
			t.Fatalf("expected lifecycle.go whitelist to pass, got %v", got)
		}
	})
}

func checkTopLevelPagesUsePageShell(root string) []string {
	pagesDir := filepath.Join(root, "frontend", "src", "pages")
	entries, err := os.ReadDir(pagesDir)
	if err != nil {
		return []string{"read frontend/src/pages: " + err.Error()}
	}
	var errs []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), "Page.tsx") {
			continue
		}
		full := filepath.Join(pagesDir, e.Name())
		data, err := os.ReadFile(full)
		if err != nil {
			errs = append(errs, "read frontend/src/pages/"+e.Name()+": "+err.Error())
			continue
		}
		if !strings.Contains(string(data), "<PageShell") {
			errs = append(errs, "frontend/src/pages/"+e.Name()+": 一级页面必须使用 <PageShell> 承载布局，请从 components/ui 导入并包裹页面内容")
		}
	}
	return errs
}

// TestFrontendTopLevelPagesUsePageShell enforces that every top-level *Page.tsx
// renders inside <PageShell>.
func TestFrontendTopLevelPagesUsePageShell(t *testing.T) {
	root := repoRoot(t)
	for _, e := range checkTopLevelPagesUsePageShell(root) {
		t.Error(e)
	}

	t.Run("negative_missing_page_shell", func(t *testing.T) {
		tmp := t.TempDir()
		pagesDir := filepath.Join(tmp, "frontend", "src", "pages")
		if err := os.MkdirAll(pagesDir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(pagesDir, "DemoPage.tsx"), []byte("export function DemoPage() { return <div>demo</div>; }\n"), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		if got := checkTopLevelPagesUsePageShell(tmp); len(got) == 0 {
			t.Fatal("expected missing <PageShell> violation for DemoPage.tsx, got none")
		}
	})
}

var (
	roundedXLAllowlist = map[string]bool{
		"frontend/src/components/Modal.tsx":                         true,
		"frontend/src/components/instances/ProfilePickerDialog.tsx": true,
		"frontend/src/pages/BookmarksPageSync.tsx":                  true,
		"frontend/src/components/ui/StatePanel.tsx":                 true,
	}
	dangerBtnAllowlist = map[string]bool{
		"frontend/src/components/Modal.tsx":     true,
		"frontend/src/components/ui/Button.tsx": true,
	}
	roundedXLRe       = regexp.MustCompile(`\brounded-xl\b`)
	top16OverlayRe    = regexp.MustCompile(`\btop-16\b`)
	disabledOpacityRe = regexp.MustCompile(`\bdisabled:opacity-(\d+)\b`)
	dangerBtnRe       = regexp.MustCompile(`variant\s*=\s*["']danger["']|\bbtnModalDanger\b`)
)

func checkFrontendUIGuardsContent(relSlash, content string) []string {
	var errs []string
	lines := strings.Split(content, "\n")
	for idx, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") {
			continue
		}
		lineNo := strconv.Itoa(idx + 1)

		if !roundedXLAllowlist[relSlash] && roundedXLRe.MatchString(line) {
			errs = append(errs, relSlash+":"+lineNo+": 业务卡片禁止使用 rounded-xl（仅弹窗外壳白名单允许），请改用 rounded-lg")
		}
		if top16OverlayRe.MatchString(line) {
			errs = append(errs, relSlash+":"+lineNo+": 禁止使用 top-16 悬浮提示覆盖层，请使用 TopBar 内联反馈槽或统一通知台")
		}
		for _, m := range disabledOpacityRe.FindAllStringSubmatch(line, -1) {
			if m[1] != "40" {
				errs = append(errs, relSlash+":"+lineNo+": 禁止使用 disabled:opacity-"+m[1]+"，禁用态请统一使用 disabled:opacity-40 disabled:cursor-not-allowed（或使用 <Button>）")
			}
		}
		if !dangerBtnAllowlist[relSlash] && dangerBtnRe.MatchString(line) {
			errs = append(errs, relSlash+":"+lineNo+": 禁止在 ConfirmDialog / ModalFooter 之外直接使用实心红危按钮（variant=\"danger\" / btnModalDanger），页面内危险操作请改用 variant=\"soft-danger\"")
		}
	}
	return errs
}

// TestFrontendUIInvariants enforces site-wide UI consistency rules:
// no rounded-xl on business cards, no top-16 floating overlays, unified
// disabled:opacity-40, and solid danger buttons restricted to Modal/ConfirmDialog.
func TestFrontendUIInvariants(t *testing.T) {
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
		for _, e := range checkFrontendUIGuardsContent(filepath.ToSlash(rel), string(content)) {
			t.Error(e)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk frontend/src: %v", err)
	}

	t.Run("negative_ui_guards", func(t *testing.T) {
		bad := `export function BadCard() {
  return (
    <div className="rounded-xl fixed top-16">
      <button className="disabled:opacity-50 disabled:opacity-60">X</button>
      <Button variant="danger">删除</Button>
    </div>
  );
}`
		got := checkFrontendUIGuardsContent("frontend/src/components/BadCard.tsx", bad)
		if len(got) < 5 {
			t.Fatalf("expected >=5 UI guard violations (rounded-xl, top-16, opacity-50, opacity-60, danger btn), got %d: %v", len(got), got)
		}
	})
}

var (
	windowNativeDialogRe     = regexp.MustCompile(`\b(?:window|globalThis)\.(?:alert|confirm|prompt)\s*\(`)
	standaloneNativeDialogRe = regexp.MustCompile(`(?:^|[^.\w$])(?:alert|confirm|prompt)\s*\(`)
	dialogDeclPrefixRe       = regexp.MustCompile(`\b(?:function|async)\s+(?:alert|confirm|prompt)\s*\(`)
)

func checkFrontendNativeDialogsContent(relSlash, content string) []string {
	var errs []string
	lines := strings.Split(content, "\n")
	for idx, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") || strings.HasPrefix(trimmed, "/*") {
			continue
		}
		lineNo := strconv.Itoa(idx + 1)
		if windowNativeDialogRe.MatchString(line) {
			errs = append(errs, relSlash+":"+lineNo+": 禁止调用原生 window/globalThis.alert / confirm / prompt，请改用 ConfirmDialog 或通知台")
			continue
		}
		if standaloneNativeDialogRe.MatchString(line) && !dialogDeclPrefixRe.MatchString(line) {
			errs = append(errs, relSlash+":"+lineNo+": 禁止调用独立原生 alert() / confirm() / prompt()，请改用 ConfirmDialog 或通知台")
		}
	}
	return errs
}

// TestFrontendNoNativeDialogs enforces that frontend/src/**/*.{ts,tsx} never
// calls browser-native window.alert/confirm/prompt or standalone alert/confirm/prompt.
func TestFrontendNoNativeDialogs(t *testing.T) {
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
		for _, e := range checkFrontendNativeDialogsContent(filepath.ToSlash(rel), string(content)) {
			t.Error(e)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk frontend/src: %v", err)
	}

	t.Run("negative_native_dialogs", func(t *testing.T) {
		bad := `export function BadDialogs() {
  window.alert("a");
  window.confirm("b");
  window.prompt("c");
  alert("d");
  if (confirm("e")) {
    const v = prompt("f");
    return v;
  }
}`
		got := checkFrontendNativeDialogsContent("frontend/src/BadDialogs.tsx", bad)
		if len(got) != 6 {
			t.Fatalf("expected 6 native dialog violations, got %d: %v", len(got), got)
		}
		good := `export function GoodDialogs(dialog: { confirm: (m: string) => void }) {
  dialog.confirm("ok");
  const onConfirm = () => {};
  onConfirm();
}`
		if gotGood := checkFrontendNativeDialogsContent("frontend/src/GoodDialogs.tsx", good); len(gotGood) != 0 {
			t.Fatalf("expected non-native method/helper calls to pass, got %v", gotGood)
		}
	})
}

var (
	canonicalNavOrder = []string{
		"instances",
		"proxyconfig",
		"bookmarks",
		"sync",
		"kernels",
		"settings",
	}
	navItemsBlockRe = regexp.MustCompile(`(?s)export\s+const\s+NAV_ITEMS\b[^=]*=\s*\[(.*?)\];`)
	navKeyRe        = regexp.MustCompile(`key\s*:\s*["']([a-z0-9_-]+)["']`)
	pageKeyBlockRe  = regexp.MustCompile(`(?s)export\s+type\s+PageKey\s*=\s*([^;]+);`)
	appPageCompRe   = regexp.MustCompile(`(?s)const\s+PAGE_COMPONENTS\b[^=]*=\s*\{(.*?)\};`)
	appCompKeyRe    = regexp.MustCompile(`(?m)^\s*["']?([a-z0-9_-]+)["']?\s*:`)
	appPagesBlockRe = regexp.MustCompile(`(?s)\(\s*\[([^\]]*)\]\s*as\s+const\s*\)\s*\.filter`)
	quotedKeyRe     = regexp.MustCompile(`["']([a-z0-9_-]+)["']`)
)

func checkFrontendNavigationConsistency(root string) []string {
	var errs []string
	read := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			errs = append(errs, "read "+rel+": "+err.Error())
			return ""
		}
		return string(b)
	}

	// 1. Parse NAV_ITEMS in navItems.ts (strict 6 items + canonical sidebar order).
	navSrc := read("frontend/src/components/layout/navItems.ts")
	var navKeys []string
	if navSrc != "" {
		m := navItemsBlockRe.FindStringSubmatch(navSrc)
		if m == nil {
			errs = append(errs, "frontend/src/components/layout/navItems.ts: 未找到 NAV_ITEMS 定义")
		} else {
			for _, km := range navKeyRe.FindAllStringSubmatch(m[1], -1) {
				navKeys = append(navKeys, km[1])
			}
			if len(navKeys) != len(canonicalNavOrder) {
				errs = append(errs, "navItems.ts: 一级导航数量必须严格为 6 页，实际为 "+strconv.Itoa(len(navKeys))+": "+strings.Join(navKeys, ", "))
			} else {
				for i, want := range canonicalNavOrder {
					if navKeys[i] != want {
						errs = append(errs, "navItems.ts: 一级导航顺序漂移，索引 "+strconv.Itoa(i)+" 为 "+strconv.Quote(navKeys[i])+"，期望 "+strconv.Quote(want))
					}
				}
			}
		}
	}

	// 2. Parse PageKey union in useAppStore.ts.
	storeSrc := read("frontend/src/stores/useAppStore.ts")
	var storeKeys []string
	if storeSrc != "" {
		m := pageKeyBlockRe.FindStringSubmatch(storeSrc)
		if m == nil {
			errs = append(errs, "frontend/src/stores/useAppStore.ts: 未找到 export type PageKey 定义")
		} else {
			for _, km := range quotedKeyRe.FindAllStringSubmatch(m[1], -1) {
				storeKeys = append(storeKeys, km[1])
			}
		}
	}

	// 3. Parse PAGE_COMPONENTS map (or rendered page array) in App.tsx.
	appSrc := read("frontend/src/App.tsx")
	var appKeys []string
	if appSrc != "" {
		if m := appPageCompRe.FindStringSubmatch(appSrc); m != nil {
			for _, km := range appCompKeyRe.FindAllStringSubmatch(m[1], -1) {
				appKeys = append(appKeys, km[1])
			}
		} else if m := appPagesBlockRe.FindStringSubmatch(appSrc); m != nil {
			for _, km := range quotedKeyRe.FindAllStringSubmatch(m[1], -1) {
				appKeys = append(appKeys, km[1])
			}
		} else {
			errs = append(errs, "frontend/src/App.tsx: 未找到一级页面映射 PAGE_COMPONENTS 或渲染数组")
		}
	}

	checkExactSet := func(source string, keys []string) {
		if len(keys) == 0 {
			return
		}
		seen := make(map[string]bool, len(keys))
		for _, k := range keys {
			if seen[k] {
				errs = append(errs, source+": 存在重复页面 key "+strconv.Quote(k))
			}
			seen[k] = true
		}
		if len(seen) != len(canonicalNavOrder) {
			errs = append(errs, source+": 一级页面集合大小必须为 6，实际为 "+strconv.Itoa(len(seen))+": "+strings.Join(keys, ", "))
		}
		wantSet := make(map[string]bool, len(canonicalNavOrder))
		for _, w := range canonicalNavOrder {
			wantSet[w] = true
			if !seen[w] {
				errs = append(errs, source+": 缺少一级页面 "+strconv.Quote(w))
			}
		}
		for _, k := range keys {
			if !wantSet[k] {
				errs = append(errs, source+": 出现未在 6 页规范中的页面 "+strconv.Quote(k))
			}
		}
	}

	checkExactSet("useAppStore.ts(PageKey)", storeKeys)
	checkExactSet("App.tsx(rendered pages)", appKeys)
	return errs
}

// TestFrontendNavigationConsistency enforces that the 6 top-level pages stay
// strictly aligned across navItems.ts (fixed 6-item sidebar order),
// useAppStore.ts (PageKey union), and App.tsx (rendered page list).
func TestFrontendNavigationConsistency(t *testing.T) {
	root := repoRoot(t)
	for _, e := range checkFrontendNavigationConsistency(root) {
		t.Error(e)
	}

	t.Run("negative_navigation_drift", func(t *testing.T) {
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
		// Reordered NAV_ITEMS (settings swapped with kernels)
		write("frontend/src/components/layout/navItems.ts", `export const NAV_ITEMS = [
  { key: "instances", label: "浏览器实例" },
  { key: "proxyconfig", label: "代理配置" },
  { key: "bookmarks", label: "书签管理" },
  { key: "sync", label: "多开同步" },
  { key: "settings", label: "系统设置" },
  { key: "kernels", label: "浏览器内核" },
];`)
		// Extra page in PageKey
		write("frontend/src/stores/useAppStore.ts", `export type PageKey = "instances" | "sync" | "bookmarks" | "proxyconfig" | "kernels" | "settings" | "logs";`)
		// Missing settings in App.tsx
		write("frontend/src/App.tsx", `const PAGE_COMPONENTS = {
  instances: InstancesPage,
  sync: SyncPage,
  bookmarks: BookmarksPage,
  proxyconfig: ProxyConfigPage,
  kernels: KernelsPage,
};`)

		got := checkFrontendNavigationConsistency(tmp)
		if len(got) < 4 {
			t.Fatalf("expected >=4 navigation consistency violations (order drift + extra PageKey + missing App page), got %d: %v", len(got), got)
		}
	})
}

var (
	// importantToastAllowlist documents the only files permitted to pass
	// `important: true` to the notification center (high-priority failures,
	// batch summaries, or explicit long-running sync/import results).
	// Ordinary success/info toasts MUST NOT set `important: true`.
	importantToastAllowlist = map[string]bool{
		"frontend/src/lib/batchNotifications.ts":   true,
		"frontend/src/lib/operations.ts":           true,
		"frontend/src/pages/BookmarksPageSync.tsx": true,
		"frontend/src/pages/InstancesPage.tsx":     true,
		"frontend/src/pages/ProxyConfigPage.tsx":   true,
	}
	importantTrueRe = regexp.MustCompile(`\bimportant\s*:\s*true\b`)
)

func checkFrontendImportantToastContent(relSlash, content string) []string {
	if importantToastAllowlist[relSlash] {
		return nil
	}
	var errs []string
	lines := strings.Split(content, "\n")
	for idx, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") || strings.HasPrefix(trimmed, "/*") {
			continue
		}
		if importantTrueRe.MatchString(line) {
			errs = append(errs, relSlash+":"+strconv.Itoa(idx+1)+": 禁止在白名单之外使用 important: true（普通成功/常规提示请走默认内联反馈；确需强提醒的失败或批量结果需经评审加入 archcheck importantToastAllowlist）")
		}
	}
	return errs
}

// TestFrontendImportantToastAllowlist prevents arbitrary abuse of
// `important: true` notifications outside the explicitly reviewed allowlist.
func TestFrontendImportantToastAllowlist(t *testing.T) {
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
		for _, e := range checkFrontendImportantToastContent(filepath.ToSlash(rel), string(content)) {
			t.Error(e)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk frontend/src: %v", err)
	}

	t.Run("negative_important_toast_abuse", func(t *testing.T) {
		bad := `notifySuccess("已保存设置", { important: true });`
		got := checkFrontendImportantToastContent("frontend/src/pages/SettingsPage.tsx", bad)
		if len(got) == 0 {
			t.Fatal("expected important: true violation in non-allowlisted SettingsPage.tsx, got none")
		}
		if gotAllowed := checkFrontendImportantToastContent("frontend/src/lib/operations.ts", bad); len(gotAllowed) != 0 {
			t.Fatalf("expected allowlisted operations.ts to pass, got %v", gotAllowed)
		}
	})
}

var h1TagRe = regexp.MustCompile(`<h1(?:\s|>)`)

func checkFrontendHeadingStructure(root string) []string {
	var errs []string
	topBarRel := "frontend/src/components/layout/TopBar.tsx"
	topBarBytes, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(topBarRel)))
	if err != nil {
		errs = append(errs, "read "+topBarRel+": "+err.Error())
	} else {
		noComments := lineCommentRe.ReplaceAllString(blockCommentRe.ReplaceAllString(string(topBarBytes), ""), "")
		if !h1TagRe.MatchString(noComments) {
			errs = append(errs, topBarRel+": 顶栏是页面主标题的唯一所有者，必须包含 <h1> 标题元素")
		}
	}

	srcDir := filepath.Join(root, "frontend", "src")
	err = filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".tsx") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash == topBarRel {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		noComments := lineCommentRe.ReplaceAllString(blockCommentRe.ReplaceAllString(string(content), ""), "")
		if h1TagRe.MatchString(noComments) {
			errs = append(errs, relSlash+": 禁止在 TopBar.tsx 之外渲染 <h1>（顶栏是页面主标题唯一所有者，页面内分段标题请使用 <h2>/<h3>）")
		}
		return nil
	})
	if err != nil {
		errs = append(errs, "walk frontend/src: "+err.Error())
	}
	return errs
}

// TestFrontendHeadingStructure enforces Single <h1> Ownership: TopBar.tsx
// renders the sole page-level <h1>, and no page or other component duplicates <h1>.
func TestFrontendHeadingStructure(t *testing.T) {
	root := repoRoot(t)
	for _, e := range checkFrontendHeadingStructure(root) {
		t.Error(e)
	}

	t.Run("negative_heading_structure", func(t *testing.T) {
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
		write("frontend/src/components/layout/TopBar.tsx", `export default function TopBar() { return <header><span>DeBrowser</span></header>; }`)
		write("frontend/src/pages/DemoPage.tsx", `export default function DemoPage() { return <PageShell variant="standard"><h1>重复标题</h1></PageShell>; }`)

		got := checkFrontendHeadingStructure(tmp)
		if len(got) < 2 {
			t.Fatalf("expected >=2 heading structure violations (missing h1 in TopBar + duplicate h1 in DemoPage), got %d: %v", len(got), got)
		}
	})
}

func checkUIPrimitivesDocumented(root string) []string {
	uiDir := filepath.Join(root, "frontend", "src", "components", "ui")
	entries, err := os.ReadDir(uiDir)
	if err != nil {
		return []string{"read frontend/src/components/ui: " + err.Error()}
	}
	archBytes, err := os.ReadFile(filepath.Join(root, "docs", "ARCHITECTURE.md"))
	if err != nil {
		return []string{"read docs/ARCHITECTURE.md: " + err.Error()}
	}
	archText := string(archBytes)

	var errs []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".tsx") {
			continue
		}
		if !strings.Contains(archText, e.Name()) {
			errs = append(errs, "docs/ARCHITECTURE.md 缺少基础 UI 原语 "+e.Name()+" 的说明，请同步更新第 5.3 节原语清单")
		}
	}
	return errs
}

// TestUIPrimitivesDocSync enforces that every component under
// frontend/src/components/ui/*.tsx is documented in docs/ARCHITECTURE.md.
func TestUIPrimitivesDocSync(t *testing.T) {
	root := repoRoot(t)
	for _, e := range checkUIPrimitivesDocumented(root) {
		t.Error(e)
	}

	t.Run("negative_undocumented_ui_primitive", func(t *testing.T) {
		tmp := t.TempDir()
		uiDir := filepath.Join(tmp, "frontend", "src", "components", "ui")
		docsDir := filepath.Join(tmp, "docs")
		if err := os.MkdirAll(uiDir, 0o755); err != nil {
			t.Fatalf("mkdir ui: %v", err)
		}
		if err := os.MkdirAll(docsDir, 0o755); err != nil {
			t.Fatalf("mkdir docs: %v", err)
		}
		if err := os.WriteFile(filepath.Join(uiDir, "NewWidget.tsx"), []byte("export function NewWidget() { return null; }\n"), 0o644); err != nil {
			t.Fatalf("write ui: %v", err)
		}
		if err := os.WriteFile(filepath.Join(docsDir, "ARCHITECTURE.md"), []byte("# Arch\n- Button.tsx\n"), 0o644); err != nil {
			t.Fatalf("write doc: %v", err)
		}
		if got := checkUIPrimitivesDocumented(tmp); len(got) == 0 {
			t.Fatal("expected undocumented UI primitive violation for NewWidget.tsx, got none")
		}
	})
}

var tightWallClockBoundRe = regexp.MustCompile(`(?:time\.Since\([^)]*\)|\belapsed\w*)\s*(?:>|>=|<|<=)\s*(?:(\d+)\s*\*\s*time\.Millisecond|time\.Millisecond\s*\*\s*(\d+))\b`)

func checkTightWallClockBounds(relSlash, content string) []string {
	var errs []string
	for idx, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") || strings.HasPrefix(trimmed, "/*") {
			continue
		}
		for _, m := range tightWallClockBoundRe.FindAllStringSubmatch(line, -1) {
			numStr := m[1]
			if numStr == "" {
				numStr = m[2]
			}
			ms, err := strconv.Atoi(numStr)
			if err == nil && ms < 500 {
				errs = append(errs, relSlash+":"+strconv.Itoa(idx+1)+": 禁止在单测中使用小于 500ms 的墙钟耗时断言（"+m[0]+"），Windows -race CI 高负载下易抖动；请改用 channel/条件同步或 >= 500ms 的宽松边界")
			}
		}
	}
	return errs
}

// TestGoTestsNoTightWallClockBounds prevents introducing brittle sub-500ms
// wall-clock elapsed assertions in Go unit tests that flake under Windows -race CI.
func TestGoTestsNoTightWallClockBounds(t *testing.T) {
	root := repoRoot(t)
	internalDir := filepath.Join(root, "internal")
	err := filepath.WalkDir(internalDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		relSlash := filepath.ToSlash(rel)
		if relSlash == "internal/archcheck/archcheck_test.go" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, e := range checkTightWallClockBounds(relSlash, string(data)) {
			t.Error(e)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal: %v", err)
	}

	t.Run("negative_tight_wall_clock_bound", func(t *testing.T) {
		bad := `if elapsed := time.Since(t0); elapsed > 200*time.Millisecond { t.Fatal("too slow") }`
		if got := checkTightWallClockBounds("internal/foo/bar_test.go", bad); len(got) == 0 {
			t.Fatal("expected tight wall-clock bound violation for 200*time.Millisecond, got none")
		}
		badReversed := `if elapsed := time.Since(t0); elapsed > time.Millisecond * 200 { t.Fatal("too slow") }`
		if got := checkTightWallClockBounds("internal/foo/bar_test.go", badReversed); len(got) == 0 {
			t.Fatal("expected tight wall-clock bound violation for time.Millisecond * 200, got none")
		}
		ok := `if elapsed := time.Since(t0); elapsed > 500*time.Millisecond { t.Fatal("too slow") }`
		if got := checkTightWallClockBounds("internal/foo/bar_test.go", ok); len(got) != 0 {
			t.Fatalf("expected >=500ms bound to pass, got %v", got)
		}
	})
}

var seqGuardDeclRe = regexp.MustCompile(`\bconst\s+([A-Za-z_][A-Za-z0-9_]*)\s*=\s*useRef\s*\(\s*createSeqGuard\s*\(`)
var useEffectStartRe = regexp.MustCompile(`useEffect\s*\(\s*\(\s*\)\s*=>\s*`)
var directArrowPrefixRe = regexp.MustCompile(`^\(\s*\)\s*=>\s*`)
var returnArrowPrefixRe = regexp.MustCompile(`\breturn\s*\(\s*\)\s*=>\s*`)

// sanitizeJSForBraceScan replaces JS/TS comments, string/regex bodies, and
// template-literal text segments with spaces (preserving newlines and template
// `${...}` expressions) in a single lexical pass. This keeps byte offsets exact
// while preventing quotes, slashes, or braces inside literals/comments from
// corrupting brace depth or stripping code.
func sanitizeJSForBraceScan(src string) string {
	out := []byte(src)
	n := len(src)
	var tmplExprDepth []int // brace depth inside active template `${...}` expressions
	canStartRegex := true

	isIdentByte := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
	}
	isRegexKeyword := func(word string) bool {
		switch word {
		case "return", "case", "throw", "typeof", "void", "delete", "in", "of", "instanceof", "new", "yield", "await", "else":
			return true
		}
		return false
	}

	scanTemplateChunk := func(start int) int {
		i := start
		for i < n {
			c := src[i]
			if c == '\\' && i+1 < n {
				out[i] = ' '
				if src[i+1] != '\n' {
					out[i+1] = ' '
				}
				i += 2
				continue
			}
			if c == '`' {
				out[i] = ' '
				canStartRegex = false
				return i + 1
			}
			if c == '$' && i+1 < n && src[i+1] == '{' {
				out[i] = ' '
				out[i+1] = ' '
				tmplExprDepth = append(tmplExprDepth, 1)
				canStartRegex = true
				return i + 2
			}
			if c != '\n' {
				out[i] = ' '
			}
			i++
		}
		return i
	}

	for i := 0; i < n; {
		c := src[i]
		// Comments
		if c == '/' && i+1 < n && src[i+1] == '/' {
			for i < n && src[i] != '\n' {
				out[i] = ' '
				i++
			}
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '*' {
			out[i], out[i+1] = ' ', ' '
			i += 2
			for i < n {
				if src[i] == '*' && i+1 < n && src[i+1] == '/' {
					out[i], out[i+1] = ' ', ' '
					i += 2
					break
				}
				if src[i] != '\n' {
					out[i] = ' '
				}
				i++
			}
			continue
		}
		// Strings
		if c == '\'' || c == '"' {
			q := c
			out[i] = ' '
			i++
			for i < n {
				if src[i] == '\\' && i+1 < n {
					out[i] = ' '
					if src[i+1] != '\n' {
						out[i+1] = ' '
					}
					i += 2
					continue
				}
				ch := src[i]
				if ch != '\n' {
					out[i] = ' '
				}
				i++
				if ch == q {
					break
				}
			}
			canStartRegex = false
			continue
		}
		// Template literal start
		if c == '`' {
			out[i] = ' '
			i = scanTemplateChunk(i + 1)
			continue
		}
		// Regex literal
		if c == '/' && canStartRegex {
			out[i] = ' '
			i++
			inClass := false
			for i < n {
				ch := src[i]
				if ch == '\n' {
					break
				}
				if ch == '\\' && i+1 < n {
					out[i] = ' '
					if src[i+1] != '\n' {
						out[i+1] = ' '
					}
					i += 2
					continue
				}
				out[i] = ' '
				i++
				if ch == '[' {
					inClass = true
				} else if ch == ']' {
					inClass = false
				} else if ch == '/' && !inClass {
					for i < n && ((src[i] >= 'a' && src[i] <= 'z') || (src[i] >= 'A' && src[i] <= 'Z')) {
						out[i] = ' '
						i++
					}
					break
				}
			}
			canStartRegex = false
			continue
		}
		// Braces (including template `${...}` resumption)
		if c == '{' {
			if len(tmplExprDepth) > 0 {
				tmplExprDepth[len(tmplExprDepth)-1]++
			}
			canStartRegex = true
			i++
			continue
		}
		if c == '}' {
			if len(tmplExprDepth) > 0 {
				top := len(tmplExprDepth) - 1
				tmplExprDepth[top]--
				if tmplExprDepth[top] == 0 {
					tmplExprDepth = tmplExprDepth[:top]
					out[i] = ' '
					i = scanTemplateChunk(i + 1)
					continue
				}
			}
			canStartRegex = true
			i++
			continue
		}
		// Identifiers/keywords
		if isIdentByte(c) {
			start := i
			for i < n && isIdentByte(src[i]) {
				i++
			}
			canStartRegex = isRegexKeyword(src[start:i])
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			i++
			continue
		}
		// Punctuation that can precede a regex literal
		switch c {
		case '(', '[', ',', ':', ';', '=', '!', '&', '|', '?', '+', '-', '*', '%', '^', '~', '<', '>':
			canStartRegex = true
		default:
			canStartRegex = false
		}
		i++
	}
	return string(out)
}

func scanBalancedBraces(sanitized string) int {
	if len(sanitized) == 0 || sanitized[0] != '{' {
		return -1
	}
	depth := 0
	for i := 0; i < len(sanitized); i++ {
		switch sanitized[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

// extractArrowBody extracts either a balanced '{...}' block or a single-expression
// arrow body up to the next newline/semicolon.
func extractArrowBody(rest string) string {
	if len(rest) == 0 {
		return ""
	}
	if rest[0] == '{' {
		if end := scanBalancedBraces(rest); end > 0 {
			return rest[:end]
		}
		return ""
	}
	if idx := strings.IndexAny(rest, "\n;"); idx >= 0 {
		return rest[:idx]
	}
	return rest
}

func extractUseEffectCleanups(sanitized string) []string {
	var blocks []string
	locs := useEffectStartRe.FindAllStringIndex(sanitized, -1)
	for _, loc := range locs {
		rest := sanitized[loc[1]:]
		if m := directArrowPrefixRe.FindStringIndex(rest); m != nil {
			if body := extractArrowBody(rest[m[1]:]); body != "" {
				blocks = append(blocks, rest[:m[1]]+body)
			}
			continue
		}
		if end := scanBalancedBraces(rest); end > 0 {
			effectBody := rest[:end]
			// Only match `return () => ...` at brace depth 1 (direct statement of
			// the useEffect callback body), ignoring nested helper functions.
			depth := 0
			for i := 0; i < len(effectBody); i++ {
				switch effectBody[i] {
				case '{':
					depth++
				case '}':
					depth--
				default:
					if depth == 1 && effectBody[i] == 'r' && (i == 0 || !((effectBody[i-1] >= 'a' && effectBody[i-1] <= 'z') || (effectBody[i-1] >= 'A' && effectBody[i-1] <= 'Z') || (effectBody[i-1] >= '0' && effectBody[i-1] <= '9') || effectBody[i-1] == '_' || effectBody[i-1] == '$')) {
						if m := returnArrowPrefixRe.FindStringIndex(effectBody[i:]); m != nil && m[0] == 0 {
							if body := extractArrowBody(effectBody[i+m[1]:]); body != "" {
								blocks = append(blocks, effectBody[i:i+m[1]]+body)
							}
						}
					}
				}
			}
		}
	}
	return blocks
}

func checkFrontendSeqGuardInvalidation(relSlash, content string) []string {
	if relSlash == "frontend/src/lib/seqGuard.ts" || !strings.Contains(content, "createSeqGuard(") {
		return nil
	}
	noComments := sanitizeJSForBraceScan(content)
	matches := seqGuardDeclRe.FindAllStringSubmatch(noComments, -1)
	if len(matches) == 0 {
		return []string{relSlash + ": calls createSeqGuard( without recognizable `const <name> = useRef(createSeqGuard(` binding; ensure it is invalidated on unmount"}
	}
	cleanupBlocks := extractUseEffectCleanups(noComments)
	var errs []string
	for _, m := range matches {
		name := m[1]
		invalidateRe := regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\.invalidate\s*\(\s*\)`)
		found := false
		for _, blk := range cleanupBlocks {
			if invalidateRe.MatchString(blk) {
				found = true
				break
			}
		}
		if !found {
			errs = append(errs, relSlash+": seqGuard "+strconv.Quote(name)+" must call "+name+".invalidate() inside a useEffect unmount cleanup callback")
		}
	}
	return errs
}

// TestFrontendSeqGuardInvalidatedOnUnmount verifies every .ts/.tsx file under
// frontend/src (excluding lib/seqGuard.ts) that calls createSeqGuard( invalidates
// each guard inside a useEffect unmount cleanup callback.
func TestFrontendSeqGuardInvalidatedOnUnmount(t *testing.T) {
	root := repoRoot(t)
	srcDir := filepath.Join(root, "frontend", "src")
	err := filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || (!strings.HasSuffix(path, ".ts") && !strings.HasSuffix(path, ".tsx")) {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		relSlash := filepath.ToSlash(rel)
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, e := range checkFrontendSeqGuardInvalidation(relSlash, string(data)) {
			t.Error(e)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk frontend/src: %v", err)
	}

	t.Run("negative_missing_unmount_invalidate", func(t *testing.T) {
		bad := `import { useRef } from "react";
import { createSeqGuard } from "../lib/seqGuard";
export function Demo() {
  const reqGuard = useRef(createSeqGuard()).current;
  const reset = () => reqGuard.invalidate();
  return reset;
}`
		if got := checkFrontendSeqGuardInvalidation("frontend/src/pages/Bad.tsx", bad); len(got) == 0 {
			t.Fatal("expected missing unmount invalidate violation, got none")
		}
		ok := `import { useEffect, useRef } from "react";
import { createSeqGuard } from "../lib/seqGuard";
export function Demo() {
  const reqGuard = useRef(createSeqGuard()).current;
  useEffect(() => () => reqGuard.invalidate(), [reqGuard]);
  return null;
}`
		if got := checkFrontendSeqGuardInvalidation("frontend/src/pages/Good.tsx", ok); len(got) != 0 {
			t.Fatalf("expected valid unmount invalidate to pass, got %v", got)
		}
		nestedOk := `import { useEffect, useRef } from "react";
import { createSeqGuard } from "../lib/seqGuard";
export function Demo() {
  const reqGuard = useRef(createSeqGuard()).current;
  useEffect(() => {
    const marker = "}";
    return () => {
      if (marker) {
        reqGuard.invalidate();
      }
    };
  }, [reqGuard]);
  return null;
}`
		if got := checkFrontendSeqGuardInvalidation("frontend/src/pages/NestedGood.tsx", nestedOk); len(got) != 0 {
			t.Fatalf("expected nested-brace cleanup with literal brace to pass, got %v", got)
		}
		nestedDead := `import { useEffect, useRef } from "react";
import { createSeqGuard } from "../lib/seqGuard";
export function Demo() {
  const reqGuard = useRef(createSeqGuard()).current;
  useEffect(() => {
    const neverCalled = () => { return () => reqGuard.invalidate(); };
    void neverCalled;
  }, [reqGuard]);
  return null;
}`
		if got := checkFrontendSeqGuardInvalidation("frontend/src/pages/DeadNested.tsx", nestedDead); len(got) == 0 {
			t.Fatal("expected nested dead return cleanup inside helper to fail, got none")
		}
		lexerEdgeOk := "import { useEffect, useRef } from \"react\";\n" +
			"import { createSeqGuard } from \"../lib/seqGuard\";\n" +
			"export function Demo(cond: boolean) {\n" +
			"  const reqGuard = useRef(createSeqGuard()).current;\n" +
			"  useEffect(() => {\n" +
			"    const s = `${cond ? `}` : \"\"}`;\n" +
			"    const r1 = /\"/; const r2 = /}/;\n" +
			"    const s2 = \" // }\";\n" +
			"    void s; void r1; void r2; void s2;\n" +
			"    return () => { if (cond) { reqGuard.invalidate(); } };\n" +
			"  }, [reqGuard, cond]);\n" +
			"  return null;\n" +
			"}"
		if got := checkFrontendSeqGuardInvalidation("frontend/src/pages/LexerEdge.tsx", lexerEdgeOk); len(got) != 0 {
			t.Fatalf("expected nested template / regex / comment-in-string cleanup to pass, got %v", got)
		}
	})
}

// TestFrontendInstanceStatusMatchesBackendModel locks the cross-layer enum contract
// bidirectionally between internal/model/model.go (InstanceStatus constants),
// frontend/src/pages/instancesLogic.ts (STATUS_LABEL keys), and
// frontend/src/components/instances/InstanceTable.tsx (STATUS_TONE keys).
func TestFrontendInstanceStatusMatchesBackendModel(t *testing.T) {
	root := repoRoot(t)
	modelBytes, err := os.ReadFile(filepath.Join(root, "internal", "model", "model.go"))
	if err != nil {
		t.Fatalf("read model.go: %v", err)
	}
	feBytes, err := os.ReadFile(filepath.Join(root, "frontend", "src", "pages", "instancesLogic.ts"))
	if err != nil {
		t.Fatalf("read instancesLogic.ts: %v", err)
	}
	tableBytes, err := os.ReadFile(filepath.Join(root, "frontend", "src", "components", "instances", "InstanceTable.tsx"))
	if err != nil {
		t.Fatalf("read InstanceTable.tsx: %v", err)
	}
	reStatus := regexp.MustCompile(`Status[A-Za-z0-9]+\s+InstanceStatus\s*=\s*"([a-z0-9_-]+)"`)
	matches := reStatus.FindAllStringSubmatch(string(modelBytes), -1)
	if len(matches) < 5 {
		t.Fatalf("expected >= 5 InstanceStatus constants in model.go, found %d", len(matches))
	}
	backendStatuses := make(map[string]bool, len(matches))
	for _, m := range matches {
		backendStatuses[m[1]] = true
	}

	extractMapKeys := func(text, anchor, fileName string) map[string]bool {
		idx := strings.Index(text, anchor)
		if idx < 0 {
			t.Fatalf("%s not found in %s", anchor, fileName)
		}
		block := text[idx:]
		if open := strings.Index(block, "{"); open >= 0 {
			block = block[open+1:]
		}
		if end := strings.Index(block, "};"); end >= 0 {
			block = block[:end]
		}
		reKey := regexp.MustCompile(`(?m)^\s*"?([a-z0-9_-]+)"?\s*:`)
		keys := make(map[string]bool)
		for _, km := range reKey.FindAllStringSubmatch(block, -1) {
			keys[km[1]] = true
		}
		return keys
	}

	checkBidirectional := func(feKeys map[string]bool, mapName, fileName string) {
		for status := range backendStatuses {
			if !feKeys[status] {
				t.Errorf("backend InstanceStatus %q missing from frontend %s in %s", status, mapName, fileName)
			}
		}
		for status := range feKeys {
			if !backendStatuses[status] {
				t.Errorf("frontend %s key %q in %s has no matching backend InstanceStatus in model.go", mapName, status, fileName)
			}
		}
	}

	labelKeys := extractMapKeys(string(feBytes), "export const STATUS_LABEL", "instancesLogic.ts")
	toneKeys := extractMapKeys(string(tableBytes), "const STATUS_TONE", "InstanceTable.tsx")
	checkBidirectional(labelKeys, "STATUS_LABEL", "instancesLogic.ts")
	checkBidirectional(toneKeys, "STATUS_TONE", "InstanceTable.tsx")
}

// TestFrontendDialogsHaveAccessibleName ensures no <Modal hideTitle omits a non-empty
// accessible title and no fixed inset-0 overlay drawer omits role="dialog" / DialogLayer.
func TestFrontendDialogsHaveAccessibleName(t *testing.T) {
	root := repoRoot(t)
	srcDir := filepath.Join(root, "frontend", "src")
	emptyHideTitle := regexp.MustCompile(`title=""[\s\S]{0,80}hideTitle|hideTitle[\s\S]{0,80}title=""`)
	err := filepath.WalkDir(srcDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".tsx") {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := string(data)
		rel, _ := filepath.Rel(root, path)
		if emptyHideTitle.MatchString(text) {
			t.Errorf("%s: <Modal hideTitle> must still pass a non-empty accessible title", filepath.ToSlash(rel))
		}
		if strings.Contains(text, `fixed inset-0`) &&
			!strings.Contains(text, `role="dialog"`) &&
			!strings.Contains(text, `DialogLayer`) &&
			!strings.Contains(text, `Modal.tsx`) {
			t.Errorf("%s: fixed inset-0 overlay must expose role=\"dialog\" or use DialogLayer/Modal", filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk frontend/src: %v", err)
	}
}

// TestPortableOnlyNoNSISInstaller locks DeBrowser's portable-only delivery model:
// no NSIS installer scripts or makensis packaging targets may exist in the repo.
func TestPortableOnlyNoNSISInstaller(t *testing.T) {
	root := repoRoot(t)
	nsisDir := filepath.Join(root, "build", "windows", "nsis")
	if _, err := os.Stat(nsisDir); err == nil {
		t.Errorf("build/windows/nsis must not exist (DeBrowser is portable-only)")
	}
	for _, rel := range []string{"Taskfile.yml", "build/Taskfile.yml", "build/windows/Taskfile.yml", ".github/workflows/ci.yml"} {
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		lower := strings.ToLower(string(data))
		if strings.Contains(lower, "makensis") || strings.Contains(lower, "nsis") {
			t.Errorf("%s must not define NSIS/makensis installer tasks (DeBrowser is portable-only)", rel)
		}
	}
}

// TestFrontendEventsMatchBackend locks the custom Wails event name contract
// bidirectionally between internal/app/app.go and frontend/src/lib/events.ts.
func TestFrontendEventsMatchBackend(t *testing.T) {
	root := repoRoot(t)
	appBytes, err := os.ReadFile(filepath.Join(root, "internal", "app", "app.go"))
	if err != nil {
		t.Fatalf("read app.go: %v", err)
	}
	feBytes, err := os.ReadFile(filepath.Join(root, "frontend", "src", "lib", "events.ts"))
	if err != nil {
		t.Fatalf("read events.ts: %v", err)
	}

	backendEvents := make(map[string]bool)
	reConst := regexp.MustCompile(`event[A-Za-z0-9]+\s*=\s*"([a-z0-9:_-]+)"`)
	for _, m := range reConst.FindAllStringSubmatch(string(appBytes), -1) {
		backendEvents[m[1]] = true
	}
	reEmit := regexp.MustCompile(`Event\.Emit\(\s*"([a-z0-9:_-]+)"`)
	for _, m := range reEmit.FindAllStringSubmatch(string(appBytes), -1) {
		backendEvents[m[1]] = true
	}
	if len(backendEvents) < 7 {
		t.Fatalf("expected >= 7 backend custom events in app.go, found %d", len(backendEvents))
	}

	feText := string(feBytes)
	idx := strings.Index(feText, "export const AppEvents")
	if idx < 0 {
		t.Fatal("export const AppEvents not found in frontend/src/lib/events.ts")
	}
	block := feText[idx:]
	if end := strings.Index(block, "} as const;"); end >= 0 {
		block = block[:end]
	}
	feEvents := make(map[string]bool)
	reVal := regexp.MustCompile(`:\s*"([a-z0-9:_-]+)"`)
	for _, m := range reVal.FindAllStringSubmatch(block, -1) {
		feEvents[m[1]] = true
	}

	for ev := range backendEvents {
		if !feEvents[ev] {
			t.Errorf("backend custom event %q in internal/app/app.go missing from AppEvents in frontend/src/lib/events.ts", ev)
		}
	}
	for ev := range feEvents {
		if !backendEvents[ev] {
			t.Errorf("frontend AppEvents entry %q in frontend/src/lib/events.ts has no matching custom event in internal/app/app.go", ev)
		}
	}

	// Typed Wails events (e.g. service.StatusEvent) must be registered in main.go,
	// match generated export const declarations in frontend/bindings/events/index.ts
	// bidirectionally, and remain subscribed in frontend/src/App.tsx.
	appSvcBytes, err := os.ReadFile(filepath.Join(root, "internal", "service", "app_service.go"))
	if err != nil {
		t.Fatalf("read app_service.go: %v", err)
	}
	mainBytes, err := os.ReadFile(filepath.Join(root, "main.go"))
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	bindingsEvBytes, err := os.ReadFile(filepath.Join(root, "frontend", "bindings", "events", "index.ts"))
	if err != nil {
		t.Fatalf("read frontend/bindings/events/index.ts: %v", err)
	}
	appTSXBytes, err := os.ReadFile(filepath.Join(root, "frontend", "src", "App.tsx"))
	if err != nil {
		t.Fatalf("read frontend/src/App.tsx: %v", err)
	}
	reBindingExport := regexp.MustCompile(`export\s+const\s+([A-Za-z0-9_]+)\s*=\s*"([a-z0-9:_-]+)"`)
	bindingExports := map[string]string{}
	for _, m := range reBindingExport.FindAllStringSubmatch(string(bindingsEvBytes), -1) {
		bindingExports[m[2]] = m[1]
	}
	reSvcEmit := regexp.MustCompile(`Event\.Emit\(\s*service\.([A-Za-z0-9]+)`)
	svcMatches := reSvcEmit.FindAllStringSubmatch(string(appBytes), -1)
	if len(svcMatches) < 1 {
		t.Fatalf("expected at least 1 typed service.* event emit in internal/app/app.go, got %d", len(svcMatches))
	}
	emittedTypedEvents := map[string]bool{}
	for _, m := range svcMatches {
		constName := m[1]
		reSvcConst := regexp.MustCompile(`\b` + regexp.QuoteMeta(constName) + `\s*=\s*"([a-z0-9:_-]+)"`)
		cm := reSvcConst.FindStringSubmatch(string(appSvcBytes))
		if cm == nil {
			t.Errorf("backend typed event constant service.%s emitted in app.go not found in internal/service/app_service.go", constName)
			continue
		}
		evName := cm[1]
		emittedTypedEvents[evName] = true
		reMainReg := regexp.MustCompile(`RegisterEvent\[[^\]]+\]\(\s*service\.` + regexp.QuoteMeta(constName) + `\s*\)`)
		if !reMainReg.Match(mainBytes) {
			t.Errorf("backend typed event service.%s (%q) missing application.RegisterEvent in main.go", constName, evName)
		}
		ident, ok := bindingExports[evName]
		if !ok {
			t.Errorf("backend typed event service.%s (%q) missing export const in frontend/bindings/events/index.ts", constName, evName)
			continue
		}
		reAppSub := regexp.MustCompile(`(?:Events\.On|subscribeTypedEvent)\(\s*` + regexp.QuoteMeta(ident) + `\s*,`)
		if !reAppSub.Match(appTSXBytes) {
			t.Errorf("typed event %s (%q) from frontend/bindings/events/index.ts not subscribed via Events.On or subscribeTypedEvent in frontend/src/App.tsx", ident, evName)
		}
	}
	for evName, ident := range bindingExports {
		if !emittedTypedEvents[evName] {
			t.Errorf("exported typed event %s (%q) in frontend/bindings/events/index.ts has no matching Event.Emit(service.*) in internal/app/app.go", ident, evName)
		}
	}
}

// TestFrontendLogCapacityBoundsMatchBackend locks the custom log capacity min/max
// constants in frontend/src/pages/SettingsPage.tsx to internal/logging/capacity.go.
func TestFrontendLogCapacityBoundsMatchBackend(t *testing.T) {
	root := repoRoot(t)
	capBytes, err := os.ReadFile(filepath.Join(root, "internal", "logging", "capacity.go"))
	if err != nil {
		t.Fatalf("read internal/logging/capacity.go: %v", err)
	}
	settingsBytes, err := os.ReadFile(filepath.Join(root, "frontend", "src", "pages", "SettingsPage.tsx"))
	if err != nil {
		t.Fatalf("read frontend/src/pages/SettingsPage.tsx: %v", err)
	}
	reMinGo := regexp.MustCompile(`const\s+MinCapacityBytes\s+int64\s*=\s*(\d+)\s*<<\s*20`)
	reMaxGo := regexp.MustCompile(`const\s+MaxCapacityBytes\s+int64\s*=\s*(\d+)\s*<<\s*30`)
	minGoM := reMinGo.FindSubmatch(capBytes)
	maxGoM := reMaxGo.FindSubmatch(capBytes)
	if minGoM == nil || maxGoM == nil {
		t.Fatalf("could not parse MinCapacityBytes/MaxCapacityBytes in internal/logging/capacity.go")
	}
	wantMinMB, _ := strconv.Atoi(string(minGoM[1]))
	wantMaxGB, _ := strconv.Atoi(string(maxGoM[1]))
	wantMaxMB := wantMaxGB * 1024

	reMinFE := regexp.MustCompile(`export\s+const\s+MIN_LOG_CAPACITY_MB\s*=\s*(\d+)`)
	reMaxFE := regexp.MustCompile(`export\s+const\s+MAX_LOG_CAPACITY_MB\s*=\s*(\d+)(?:\s*\*\s*(\d+))?`)
	minFEM := reMinFE.FindSubmatch(settingsBytes)
	maxFEM := reMaxFE.FindSubmatch(settingsBytes)
	if minFEM == nil || maxFEM == nil {
		t.Fatalf("frontend/src/pages/SettingsPage.tsx must export MIN_LOG_CAPACITY_MB and MAX_LOG_CAPACITY_MB")
	}
	gotMinMB, _ := strconv.Atoi(string(minFEM[1]))
	gotMaxMB, _ := strconv.Atoi(string(maxFEM[1]))
	if len(maxFEM[2]) > 0 {
		mul, _ := strconv.Atoi(string(maxFEM[2]))
		gotMaxMB *= mul
	}
	if gotMinMB != wantMinMB {
		t.Errorf("SettingsPage MIN_LOG_CAPACITY_MB = %d, backend MinCapacityBytes = %d MB", gotMinMB, wantMinMB)
	}
	if gotMaxMB != wantMaxMB {
		t.Errorf("SettingsPage MAX_LOG_CAPACITY_MB = %d, backend MaxCapacityBytes = %d MB (%d GB)", gotMaxMB, wantMaxMB, wantMaxGB)
	}
}
