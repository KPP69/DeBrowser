// Package archcheck mechanically enforces DeBrowser's Go architecture,
// security, cross-layer contract, and documentation invariants via Go AST
// and repository checks. Pure frontend AST checks live in
// frontend/tests/frontendArchGates.test.mjs (native TypeScript Compiler API).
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

func importAliases(file *ast.File, targetPkg, defaultName string) map[string]bool {
	aliases := map[string]bool{}
	for _, imp := range file.Imports {
		impPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil || impPath != targetPkg {
			continue
		}
		if imp.Name == nil {
			aliases[defaultName] = true
		} else if imp.Name.Name != "_" && imp.Name.Name != "." {
			aliases[imp.Name.Name] = true
		}
	}
	return aliases
}

func collectProdGoFiles(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read repo root: %v", err)
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), "main") && strings.HasSuffix(e.Name(), ".go") && !strings.HasSuffix(e.Name(), "_test.go") {
			files = append(files, filepath.Join(root, e.Name()))
		}
	}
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

var sensitiveFieldNameRe = regexp.MustCompile(`(?i)(secret|password|token|subscriptionurl|configjson|cookie|privatekey|private_key|apikey|api_key|authkey|auth_key|accesskey|access_key|credential|passphrase|bearer|jwt)`)

func checkSecretStructFieldsInDir(dirPath, relPrefix string, structFilter func(string) bool) (map[string]map[string]string, int, []string) {
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return nil, 0, []string{"read " + relPrefix + ": " + err.Error()}
	}
	foundFields := make(map[string]map[string]string)
	fset := token.NewFileSet()
	structCount := 0
	var errs []string

	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dirPath, e.Name()), nil, 0)
		if err != nil {
			errs = append(errs, "parse "+relPrefix+e.Name()+": "+err.Error())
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
				structName := ts.Name.Name
				if structFilter != nil && !structFilter(structName) {
					continue
				}
				structCount++
				if foundFields[structName] == nil {
					foundFields[structName] = make(map[string]string)
				}
				var scanStruct func(prefix string, s *ast.StructType, topLevel bool)
				scanStruct = func(prefix string, s *ast.StructType, topLevel bool) {
					if s == nil || s.Fields == nil {
						return
					}
					for _, field := range s.Fields.List {
						var jsonTag string
						if field.Tag != nil {
							if unquoted, err := strconv.Unquote(field.Tag.Value); err == nil {
								jsonTag = reflect.StructTag(unquoted).Get("json")
							}
						}
						for _, name := range field.Names {
							if !name.IsExported() {
								continue
							}
							if topLevel {
								foundFields[structName][name.Name] = jsonTag
							}
							// Ephemeral in-memory UI search session handle, not a credential.
							if relPrefix == "internal/service/" && prefix == "BookmarkSearchResult" && name.Name == "Token" {
								continue
							}
							if sensitiveFieldNameRe.MatchString(name.Name) && jsonTag != "-" {
								errs = append(errs, relPrefix+e.Name()+": sensitive field "+prefix+"."+name.Name+" must have json:\"-\", got json:"+strconv.Quote(jsonTag))
							}
							// Recursively inspect inline anonymous structs unless the parent field itself is hidden.
							if jsonTag != "-" {
								ft := field.Type
								for {
									switch t := ft.(type) {
									case *ast.StarExpr:
										ft = t.X
										continue
									case *ast.ArrayType:
										ft = t.Elt
										continue
									case *ast.MapType:
										ft = t.Value
										continue
									}
									break
								}
								if nested, ok := ft.(*ast.StructType); ok {
									scanStruct(prefix+"."+name.Name, nested, false)
								}
							}
						}
					}
				}
				scanStruct(structName, st, true)
			}
		}
	}
	return foundFields, structCount, errs
}

func checkSecretModelAndViewFields(root string) []string {
	requiredHidden := map[string][]string{
		"ProxySource": {"SubscriptionURL", "FileName"},
		"ProxyNode":   {"ConfigJSON"},
	}
	foundFields, structCount, errs := checkSecretStructFieldsInDir(filepath.Join(root, "internal", "model"), "internal/model/", nil)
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

	serviceDir := filepath.Join(root, "internal", "service")
	if _, err := os.Stat(serviceDir); err == nil {
		_, _, svcErrs := checkSecretStructFieldsInDir(serviceDir, "internal/service/", func(name string) bool {
			return len(name) > 0 && name[0] >= 'A' && name[0] <= 'Z'
		})
		errs = append(errs, svcErrs...)
	}
	return errs
}

// TestSecretModelFieldsHiddenFromJSON enforces via Go AST scanning that all
// secret/sensitive exported fields across internal/model/*.go structs AND
// all exported internal/service/*.go structs carry json:"-".
func TestSecretModelFieldsHiddenFromJSON(t *testing.T) {
	root := repoRoot(t)
	for _, e := range checkSecretModelAndViewFields(root) {
		t.Error(e)
	}

	t.Run("negative_exposed_secret_model_and_view_field", func(t *testing.T) {
		tmp := t.TempDir()
		modelDir := filepath.Join(tmp, "internal", "model")
		serviceDir := filepath.Join(tmp, "internal", "service")
		if err := os.MkdirAll(modelDir, 0o755); err != nil {
			t.Fatalf("mkdir model: %v", err)
		}
		if err := os.MkdirAll(serviceDir, 0o755); err != nil {
			t.Fatalf("mkdir service: %v", err)
		}
		badModel := `package model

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

type BookmarkSearchResult struct {
	Token string ` + "`json:\"token\"`" + `
}
`
		badView := `package service

type ProxyDebugView struct {
	ControllerSecret string ` + "`json:\"controllerSecret\"`" + `
}

type ExportedConfigDTO struct {
	ApiKey string ` + "`json:\"apiKey\"`" + `
}
`
		if err := os.WriteFile(filepath.Join(modelDir, "model.go"), []byte(badModel), 0o644); err != nil {
			t.Fatalf("write model: %v", err)
		}
		if err := os.WriteFile(filepath.Join(serviceDir, "view.go"), []byte(badView), 0o644); err != nil {
			t.Fatalf("write view: %v", err)
		}
		got := checkSecretModelAndViewFields(tmp)
		if len(got) < 6 {
			t.Fatalf("expected >=6 exposed secret field violations (FileName, AccessToken, Password, model.BookmarkSearchResult.Token, ProxyDebugView.ControllerSecret, ExportedConfigDTO.ApiKey), got %d: %v", len(got), got)
		}
	})
}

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
			errs = append(errs, relSlash+": internal/service 禁止直接依赖 Wails 运行时包 "+strconv.Quote(impPath))
		}
	}
	return errs
}

func isForbiddenPortableLiteral(val string) bool {
	lower := strings.ToLower(strings.ReplaceAll(val, `\`, "/"))
	for _, name := range []string{"debrowser.db", "settings.json", "webview2-data"} {
		if lower == name || strings.HasSuffix(lower, "/"+name) {
			return true
		}
	}
	return false
}

func checkPortableBoundaryFile(relSlash string, file *ast.File) []string {
	var errs []string
	inPaths := strings.HasPrefix(relSlash, "internal/paths/")
	osAliases := importAliases(file, "os", "os")
	syscallAliases := importAliases(file, "syscall", "syscall")

	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			sel, ok := node.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			ident, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			if osAliases[ident.Name] {
				switch sel.Sel.Name {
				case "UserConfigDir", "UserCacheDir", "UserHomeDir", "Environ":
					errs = append(errs, relSlash+": forbidden call "+ident.Name+"."+sel.Sel.Name+" (portable-only invariant)")
				case "Getenv", "LookupEnv":
					if len(node.Args) > 0 {
						if lit, ok := node.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							envName := strings.ToUpper(strings.Trim(lit.Value, "`\""))
							if envName == "APPDATA" || envName == "LOCALAPPDATA" {
								errs = append(errs, relSlash+": forbidden "+envName+" lookup (portable-only invariant)")
							}
						}
					}
				}
			}
			if syscallAliases[ident.Name] && sel.Sel.Name == "Getenv" && len(node.Args) > 0 {
				if lit, ok := node.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					envName := strings.ToUpper(strings.Trim(lit.Value, "`\""))
					if envName == "APPDATA" || envName == "LOCALAPPDATA" {
						errs = append(errs, relSlash+": forbidden syscall.Getenv("+envName+") lookup (portable-only invariant)")
					}
				}
			}
		case *ast.BasicLit:
			if !inPaths && node.Kind == token.STRING {
				val, err := strconv.Unquote(node.Value)
				if err != nil {
					val = strings.Trim(node.Value, "`\"")
				}
				if isForbiddenPortableLiteral(val) {
					errs = append(errs, relSlash+": hardcoded portable path literal "+strconv.Quote(val)+" outside internal/paths")
				}
			}
		}
		return true
	})
	return errs
}

var allowLANTrueRe = regexp.MustCompile(`["']?allow-lan["']?\s*:\s*true`)
var wildcardIPv4Re = regexp.MustCompile(`(^|[^0-9.])0\.0\.0\.0($|[^0-9.])`)

func checkLoopbackOnlyFile(relSlash string, file *ast.File) []string {
	var errs []string
	netAliases := importAliases(file, "net", "net")
	httpAliases := importAliases(file, "net/http", "http")
	tlsAliases := importAliases(file, "crypto/tls", "tls")

	checkAddrArg := func(api string, arg ast.Expr) {
		if bin, ok := arg.(*ast.BinaryExpr); ok && bin.Op == token.ADD {
			for {
				if leftBin, ok := bin.X.(*ast.BinaryExpr); ok && leftBin.Op == token.ADD {
					bin = leftBin
					continue
				}
				break
			}
			arg = bin.X
		}
		addrLit, ok := arg.(*ast.BasicLit)
		if !ok || addrLit.Kind != token.STRING {
			errs = append(errs, relSlash+": "+api+" must bind explicit 127.0.0.1 literal")
			return
		}
		addr, err := strconv.Unquote(addrLit.Value)
		if err != nil {
			addr = strings.Trim(addrLit.Value, "`\"")
		}
		if !strings.HasPrefix(addr, "127.0.0.1:") {
			errs = append(errs, relSlash+": "+api+"("+strconv.Quote(addr)+") must bind 127.0.0.1 only")
		}
	}

	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				if ident, ok := sel.X.(*ast.Ident); ok && netAliases[ident.Name] {
					switch sel.Sel.Name {
					case "Listen":
						if len(node.Args) >= 2 {
							checkAddrArg("net.Listen", node.Args[1])
						}
					case "ListenTCP", "ListenUDP", "ListenPacket":
						errs = append(errs, relSlash+": net."+sel.Sel.Name+" is forbidden; use net.Listen(\"tcp\", \"127.0.0.1:...\")")
					}
				}
				if ident, ok := sel.X.(*ast.Ident); ok && tlsAliases[ident.Name] && sel.Sel.Name == "Listen" && len(node.Args) >= 2 {
					checkAddrArg("tls.Listen", node.Args[1])
				}
				if ident, ok := sel.X.(*ast.Ident); ok && httpAliases[ident.Name] && (sel.Sel.Name == "ListenAndServe" || sel.Sel.Name == "ListenAndServeTLS") && len(node.Args) >= 1 {
					checkAddrArg("http."+sel.Sel.Name, node.Args[0])
				}
				if sel.Sel.Name == "Listen" && len(node.Args) >= 3 {
					checkAddrArg("ListenConfig.Listen", node.Args[2])
				}
			}
		case *ast.CompositeLit:
			if sel, ok := node.Type.(*ast.SelectorExpr); ok {
				if ident, ok := sel.X.(*ast.Ident); ok && httpAliases[ident.Name] && sel.Sel.Name == "Server" {
					for _, elt := range node.Elts {
						kv, ok := elt.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Addr" {
							checkAddrArg("http.Server{Addr: ...}", kv.Value)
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
				if allowLANTrueRe.MatchString(lower) || wildcardIPv4Re.MatchString(lower) || strings.Contains(lower, "[::]:") {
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
	osAliases := importAliases(file, "os", "os")
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			if ident, ok := sel.X.(*ast.Ident); ok && osAliases[ident.Name] && sel.Sel.Name == "MkdirTemp" {
				errs = append(errs, relSlash+": forbidden "+ident.Name+".MkdirTemp in test (use t.TempDir())")
			}
		}
		return true
	})
	return errs
}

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

	t.Run("negative_portable_boundary_aliases_and_prefixed_paths", func(t *testing.T) {
		bad := `package main
import (
	o "os"
	sc "syscall"
)
func f() {
	_, _ = o.UserHomeDir()
	_ = o.Getenv("LOCALAPPDATA")
	_ = o.Environ()
	_, _ = sc.Getenv("APPDATA")
	_ = "data/debrowser.db"
}
`
		f, err := parser.ParseFile(token.NewFileSet(), "main.go", bad, 0)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		got := checkPortableBoundaryFile("main.go", f)
		if len(got) < 5 {
			t.Fatalf("expected >=5 portable boundary violations (aliased UserHomeDir/Getenv/Environ, syscall.Getenv, prefixed debrowser.db), got %d: %v", len(got), got)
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
		if got := checkLayeringFile("internal/newlower/bad.go", f, discovered); len(got) == 0 {
			t.Fatal("expected layering DAG violation for auto-discovered newlower -> service, got none")
		}
	})
}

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
		if got := checkServiceBoundaryFile("internal/service/bad.go", f); len(got) < 2 {
			t.Fatalf("expected >=2 service boundary violations, got %d: %v", len(got), got)
		}
	})
}

func checkNoExportedShutdownOnServicesFile(relSlash string, file *ast.File) []string {
	var errs []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 {
			continue
		}
		name := fn.Name.Name
		if name != "ServiceShutdown" && name != "Shutdown" {
			continue
		}
		recvType := fn.Recv.List[0].Type
		if star, ok := recvType.(*ast.StarExpr); ok {
			recvType = star.X
		}
		if ident, ok := recvType.(*ast.Ident); ok && strings.HasSuffix(ident.Name, "Service") {
			errs = append(errs, relSlash+": Wails service "+ident.Name+" must not export "+name+"() (use unexported shutdown() + ShutdownServices to avoid unordered Wails LIFO shutdown and RPC binding leaks)")
		}
	}
	return errs
}

// TestNoExportedServiceShutdownOnWailsServices AST-verifies that no *Service
// struct in internal/service exports ServiceShutdown() or Shutdown().
func TestNoExportedServiceShutdownOnWailsServices(t *testing.T) {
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
		for _, e := range checkNoExportedShutdownOnServicesFile(relSlash, file) {
			t.Error(e)
		}
	}

	t.Run("negative_exported_shutdown_method", func(t *testing.T) {
		bad := `package service
type DemoService struct{}
func (s *DemoService) ServiceShutdown() error { return nil }
func (s *DemoService) Shutdown() error { return nil }
func (s *DemoService) shutdown() error { return nil }
`
		f, err := parser.ParseFile(token.NewFileSet(), "internal/service/demo.go", bad, 0)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		got := checkNoExportedShutdownOnServicesFile("internal/service/demo.go", f)
		if len(got) != 2 {
			t.Fatalf("expected 2 exported shutdown violations (ServiceShutdown + Shutdown), got %d: %v", len(got), got)
		}
	})
}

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
		for _, tc := range []struct {
			name string
			src  string
		}{
			{"allow_lan_no_space", `package mihomo; var _ = "allow-lan:true"`},
			{"allow_lan_quoted_yaml", `package mihomo; var _ = "\"allow-lan\": true"`},
			{"ipv6_wildcard", `package mihomo; var _ = "external-controller: [::]:9090"`},
			{"http_listen_and_serve", `package mihomo; import "net/http"; func g() { _ = http.ListenAndServe(":8080", nil) }`},
			{"http_server_struct", `package mihomo; import h "net/http"; func g() { _ = &h.Server{Addr: ":8080"} }`},
			{"net_listen_tcp", `package mihomo; import "net"; func g() { _, _ = net.ListenTCP("tcp", &net.TCPAddr{Port: 8080}) }`},
			{"net_listen_udp", `package mihomo; import "net"; func g() { _, _ = net.ListenUDP("udp", nil) }`},
			{"net_listen_packet", `package mihomo; import "net"; func g() { _, _ = net.ListenPacket("udp", ":8080") }`},
			{"net_listen_var_proto", `package mihomo; import "net"; func g(proto string) { _, _ = net.Listen(proto, ":8080") }`},
			{"tls_listen", `package mihomo; import "crypto/tls"; func g() { _, _ = tls.Listen("tcp", ":8443", nil) }`},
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

	t.Run("negative_no_mkdir_temp_aliased", func(t *testing.T) {
		bad := `package sample_test
import o "os"
func f() { _, _ = o.MkdirTemp("", "leak-*") }
`
		f, err := parser.ParseFile(token.NewFileSet(), "internal/sample/bad_test.go", bad, 0)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if got := checkNoMkdirTempFile("internal/sample/bad_test.go", f); len(got) == 0 {
			t.Fatal("expected aliased o.MkdirTemp violation, got none")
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
		return append(errs, "no migrations found")
	}
	sort.Ints(nums)
	for i, n := range nums {
		if want := i + 1; n != want {
			errs = append(errs, "migration numbering gap/duplicate: index "+strconv.Itoa(i)+" has "+strconv.Itoa(n)+", want "+strconv.Itoa(want))
		}
	}
	return errs
}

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
		if got := checkMigrationsSequentialNaming(tmp); len(got) < 2 {
			t.Fatalf("expected >=2 migration violations, got %d: %v", len(got), got)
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
	testsDir := filepath.Join(root, "frontend", "tests")
	var errs []string
	err = filepath.WalkDir(testsDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.Contains(d.Name(), ".test.") {
			return err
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
		if err := os.WriteFile(filepath.Join(tmp, "frontend", "package.json"), []byte(`{"scripts":{"test":"node --test tests/known.test.ts"}}`), 0o644); err != nil {
			t.Fatalf("write package.json: %v", err)
		}
		for _, f := range []string{"known.test.ts", "orphan.test.ts"} {
			if err := os.WriteFile(filepath.Join(testsDir, f), []byte("// test\n"), 0o644); err != nil {
				t.Fatalf("write %s: %v", f, err)
			}
		}
		if got := checkFrontendTestsRegistered(tmp); len(got) == 0 {
			t.Fatal("expected unregistered frontend test violation, got none")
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
	verGo := read("internal/version/version.go")
	mGo := regexp.MustCompile(`const\s+Version\s*=\s*"([^"]+)"`).FindStringSubmatch(verGo)
	if mGo == nil {
		return append(errs, "internal/version/version.go: could not find const Version")
	}
	want := mGo[1]

	if pkgRaw := read("frontend/package.json"); pkgRaw != "" {
		var pkg struct {
			Version string `json:"version"`
		}
		if err := json.Unmarshal([]byte(pkgRaw), &pkg); err != nil {
			errs = append(errs, "parse frontend/package.json: "+err.Error())
		} else if pkg.Version != want {
			errs = append(errs, "frontend/package.json version "+strconv.Quote(pkg.Version)+" != internal/version "+strconv.Quote(want))
		}
	}
	if cfgYml := read("build/config.yml"); cfgYml != "" {
		mCfg := regexp.MustCompile(`(?m)^\s+version:\s*"([^"]+)"`).FindStringSubmatch(cfgYml)
		if mCfg == nil {
			errs = append(errs, "build/config.yml: could not find indented info.version")
		} else if mCfg[1] != want {
			errs = append(errs, "build/config.yml version "+strconv.Quote(mCfg[1])+" != internal/version "+strconv.Quote(want))
		}
	}
	if infoRaw := read("build/windows/info.json"); infoRaw != "" {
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
	if manifest := read("build/windows/wails.exe.manifest"); manifest != "" {
		mMan := regexp.MustCompile(`name="com\.debrowser\.app"\s+version="([^"]+)"`).FindStringSubmatch(manifest)
		if mMan == nil {
			errs = append(errs, "build/windows/wails.exe.manifest: could not find com.debrowser.app version")
		} else if mMan[1] != want {
			errs = append(errs, "build/windows/wails.exe.manifest version "+strconv.Quote(mMan[1])+" != internal/version "+strconv.Quote(want))
		}
	}
	return errs
}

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
		if got := checkVersionConsistency(tmp); len(got) < 2 {
			t.Fatalf("expected >=2 version drift violations, got %v", got)
		}
	})
}

func checkMarkdownLinksResolve(root string) []string {
	docFiles := []string{"README.md", "AGENTS.md", "CHANGELOG.md"}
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
		if got := checkMarkdownLinksResolve(tmp); len(got) == 0 {
			t.Fatal("expected broken relative link violation, got none")
		}
	})
}

func checkDatabaseDocListsMigrations(root string) []string {
	dbDoc, err := os.ReadFile(filepath.Join(root, "docs", "DATABASE.md"))
	if err != nil {
		return []string{"read docs/DATABASE.md: " + err.Error()}
	}
	docText := string(dbDoc)
	entries, err := os.ReadDir(filepath.Join(root, "internal", "database", "migrations"))
	if err != nil {
		return []string{"read internal/database/migrations: " + err.Error()}
	}
	var errs []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") && !strings.Contains(docText, e.Name()) {
			errs = append(errs, "docs/DATABASE.md does not mention migration "+e.Name())
		}
	}
	return errs
}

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
		write("internal/database/migrations/0002_instance_notes.sql", "SELECT 1;")
		if got := checkDatabaseDocListsMigrations(tmp); len(got) == 0 {
			t.Fatal("expected missing migration doc violation, got none")
		}
	})
}

func checkCIWorkflowContent(ci string) []string {
	var errs []string
	if m := regexp.MustCompile(`AGENTS\.md section \d+`).FindString(ci); m != "" {
		errs = append(errs, ".github/workflows/ci.yml cites stale "+strconv.Quote(m))
	}
	if regexp.MustCompile(`branches:\s*\[[^\]]*\bdevelop\b[^\]]*\]`).MatchString(ci) {
		errs = append(errs, ".github/workflows/ci.yml references stale 'develop' branch instead of [main, dev, test]")
	}
	if !regexp.MustCompile(`branches:\s*\[[^\]]*(?:\btest\b|"\*\*"|'\*\*')[^\]]*\]`).MatchString(ci) {
		errs = append(errs, ".github/workflows/ci.yml push branches 必须覆盖 test 分支")
	}
	return errs
}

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
		bad := "# See AGENTS.md section 9\non:\n  push:\n    branches: [main, develop]\n"
		if got := checkCIWorkflowContent(bad); len(got) < 3 {
			t.Fatalf("expected >=3 CI workflow violations, got %d: %v", len(got), got)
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
		if rel := "tests/" + e.Name(); !strings.Contains(docText, rel) {
			errs = append(errs, "docs/DEVELOPMENT.md does not mention frontend test "+rel)
		}
	}
	return errs
}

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
		if got := checkDevelopmentDocListsFrontendTests(tmp); len(got) == 0 {
			t.Fatal("expected undocumented frontend test violation, got none")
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
	timeAliases := importAliases(file, "time", "time")
	var errs []string
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.GoStmt:
			line := fset.Position(node.Go).Line
			errs = append(errs, relSlash+":"+strconv.Itoa(line)+": 生产代码禁止使用裸 go 语句，请改用 lifecycle.SafeGo 包裹后台协程以捕获 panic 并记录堆栈")
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				if ident, ok := sel.X.(*ast.Ident); ok && timeAliases[ident.Name] && sel.Sel.Name == "AfterFunc" {
					line := fset.Position(node.Pos()).Line
					errs = append(errs, relSlash+":"+strconv.Itoa(line)+": 生产代码禁止使用裸 time.AfterFunc（会启动未捕获 panic 的后台协程），请改用 lifecycle.SafeGo + time.NewTimer")
				}
			}
		}
		return true
	})
	return errs
}

// TestGoProdNoBareGoroutines enforces that all production Go goroutines (in
// main*.go and internal/**/*.go) are launched via lifecycle.SafeGo and never
// via bare `go` statements or `time.AfterFunc`.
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

	t.Run("negative_bare_go_and_afterfunc", func(t *testing.T) {
		bad := "package service\nimport tm \"time\"\nfunc f() { go func() {}(); tm.AfterFunc(tm.Second, func() {}) }\n"
		fsBad := token.NewFileSet()
		f, err := parser.ParseFile(fsBad, "internal/service/bad.go", bad, 0)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if got := checkNoBareGoFile("internal/service/bad.go", fsBad, f); len(got) != 2 {
			t.Fatalf("expected 2 violations (bare go + aliased time.AfterFunc), got %d: %v", len(got), got)
		}
		if got := checkNoBareGoFile("internal/lifecycle/lifecycle.go", fsBad, f); len(got) != 0 {
			t.Fatalf("expected lifecycle.go whitelist to pass, got %v", got)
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
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".tsx") && !strings.Contains(archText, e.Name()) {
			errs = append(errs, "docs/ARCHITECTURE.md 缺少基础 UI 原语 "+e.Name()+" 的说明，请同步更新第 5.3 节原语清单")
		}
	}
	return errs
}

func TestUIPrimitivesDocSync(t *testing.T) {
	root := repoRoot(t)
	for _, e := range checkUIPrimitivesDocumented(root) {
		t.Error(e)
	}

	t.Run("negative_undocumented_ui_primitive", func(t *testing.T) {
		tmp := t.TempDir()
		if err := os.MkdirAll(filepath.Join(tmp, "frontend", "src", "components", "ui"), 0o755); err != nil {
			t.Fatalf("mkdir ui: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(tmp, "docs"), 0o755); err != nil {
			t.Fatalf("mkdir docs: %v", err)
		}
		if err := os.WriteFile(filepath.Join(tmp, "frontend", "src", "components", "ui", "NewWidget.tsx"), []byte("export function NewWidget() { return null; }\n"), 0o644); err != nil {
			t.Fatalf("write ui: %v", err)
		}
		if err := os.WriteFile(filepath.Join(tmp, "docs", "ARCHITECTURE.md"), []byte("# Arch\n- Button.tsx\n"), 0o644); err != nil {
			t.Fatalf("write doc: %v", err)
		}
		if got := checkUIPrimitivesDocumented(tmp); len(got) == 0 {
			t.Fatal("expected undocumented UI primitive violation, got none")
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
			if ms, err := strconv.Atoi(numStr); err == nil && ms < 500 {
				errs = append(errs, relSlash+":"+strconv.Itoa(idx+1)+": 禁止在单测中使用小于 500ms 的墙钟耗时断言（"+m[0]+"）")
			}
		}
	}
	return errs
}

func TestGoTestsNoTightWallClockBounds(t *testing.T) {
	root := repoRoot(t)
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return err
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
		if got := checkTightWallClockBounds("internal/foo/bar_test.go", `if elapsed := time.Since(t0); elapsed > 200*time.Millisecond {}`); len(got) == 0 {
			t.Fatal("expected tight wall-clock bound violation")
		}
		if got := checkTightWallClockBounds("internal/foo/bar_test.go", `if elapsed := time.Since(t0); elapsed > 500*time.Millisecond {}`); len(got) != 0 {
			t.Fatalf("expected >=500ms bound to pass, got %v", got)
		}
	})
}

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
	checkBidirectional(extractMapKeys(string(feBytes), "export const STATUS_LABEL", "instancesLogic.ts"), "STATUS_LABEL", "instancesLogic.ts")
	checkBidirectional(extractMapKeys(string(tableBytes), "const STATUS_TONE", "InstanceTable.tsx"), "STATUS_TONE", "InstanceTable.tsx")
}

func TestPortableOnlyNoNSISInstaller(t *testing.T) {
	root := repoRoot(t)
	if _, err := os.Stat(filepath.Join(root, "build", "windows", "nsis")); err == nil {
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
	for _, m := range regexp.MustCompile(`event[A-Za-z0-9]+\s*=\s*"([a-z0-9:_-]+)"`).FindAllStringSubmatch(string(appBytes), -1) {
		backendEvents[m[1]] = true
	}
	for _, m := range regexp.MustCompile(`Event\.Emit\(\s*"([a-z0-9:_-]+)"`).FindAllStringSubmatch(string(appBytes), -1) {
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
	for _, m := range regexp.MustCompile(`:\s*"([a-z0-9:_-]+)"`).FindAllStringSubmatch(block, -1) {
		feEvents[m[1]] = true
	}
	for ev := range backendEvents {
		if !feEvents[ev] {
			t.Errorf("backend custom event %q missing from frontend AppEvents", ev)
		}
	}
	for ev := range feEvents {
		if !backendEvents[ev] {
			t.Errorf("frontend AppEvents entry %q has no matching backend event", ev)
		}
	}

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
	bindingExports := map[string]string{}
	for _, m := range regexp.MustCompile(`export\s+const\s+([A-Za-z0-9_]+)\s*=\s*"([a-z0-9:_-]+)"`).FindAllStringSubmatch(string(bindingsEvBytes), -1) {
		bindingExports[m[2]] = m[1]
	}
	svcMatches := regexp.MustCompile(`Event\.Emit\(\s*service\.([A-Za-z0-9]+)`).FindAllStringSubmatch(string(appBytes), -1)
	if len(svcMatches) < 1 {
		t.Fatalf("expected >= 1 typed service.* event emit in app.go")
	}
	emittedTypedEvents := map[string]bool{}
	for _, m := range svcMatches {
		constName := m[1]
		cm := regexp.MustCompile(`\b` + regexp.QuoteMeta(constName) + `\s*=\s*"([a-z0-9:_-]+)"`).FindStringSubmatch(string(appSvcBytes))
		if cm == nil {
			t.Errorf("typed event service.%s not found in app_service.go", constName)
			continue
		}
		evName := cm[1]
		emittedTypedEvents[evName] = true
		if !regexp.MustCompile(`RegisterEvent\[[^\]]+\]\(\s*service\.` + regexp.QuoteMeta(constName) + `\s*\)`).Match(mainBytes) {
			t.Errorf("typed event service.%s (%q) missing application.RegisterEvent in main.go", constName, evName)
		}
		ident, ok := bindingExports[evName]
		if !ok {
			t.Errorf("typed event service.%s (%q) missing in frontend/bindings/events/index.ts", constName, evName)
			continue
		}
		if !regexp.MustCompile(`(?:Events\.On|subscribeTypedEvent)\(\s*` + regexp.QuoteMeta(ident) + `\s*,`).Match(appTSXBytes) {
			t.Errorf("typed event %s (%q) not subscribed in frontend/src/App.tsx", ident, evName)
		}
	}
	for evName, ident := range bindingExports {
		if !emittedTypedEvents[evName] {
			t.Errorf("exported typed event %s (%q) has no matching Event.Emit(service.*) in app.go", ident, evName)
		}
	}
}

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
	minGoM := regexp.MustCompile(`const\s+MinCapacityBytes\s+int64\s*=\s*(\d+)\s*<<\s*20`).FindSubmatch(capBytes)
	maxGoM := regexp.MustCompile(`const\s+MaxCapacityBytes\s+int64\s*=\s*(\d+)\s*<<\s*30`).FindSubmatch(capBytes)
	if minGoM == nil || maxGoM == nil {
		t.Fatalf("could not parse MinCapacityBytes/MaxCapacityBytes in capacity.go")
	}
	wantMinMB, _ := strconv.Atoi(string(minGoM[1]))
	wantMaxGB, _ := strconv.Atoi(string(maxGoM[1]))
	wantMaxMB := wantMaxGB * 1024

	minFEM := regexp.MustCompile(`export\s+const\s+MIN_LOG_CAPACITY_MB\s*=\s*(\d+)`).FindSubmatch(settingsBytes)
	maxFEM := regexp.MustCompile(`export\s+const\s+MAX_LOG_CAPACITY_MB\s*=\s*(\d+)(?:\s*\*\s*(\d+))?`).FindSubmatch(settingsBytes)
	if minFEM == nil || maxFEM == nil {
		t.Fatalf("SettingsPage.tsx must export MIN_LOG_CAPACITY_MB and MAX_LOG_CAPACITY_MB")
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
		t.Errorf("SettingsPage MAX_LOG_CAPACITY_MB = %d, backend MaxCapacityBytes = %d MB", gotMaxMB, wantMaxMB)
	}
}
