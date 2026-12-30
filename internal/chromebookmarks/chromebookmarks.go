// Package chromebookmarks reads and writes Chromium's native Bookmarks JSON
// document as raw maps so unknown fields, GUIDs, timestamps and roots survive
// round trips untouched. Callers must only invoke it for stopped browsers.
package chromebookmarks

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/KPP69/DeBrowser/internal/winfs"
)

// FileName is the bookmarks document name inside a profile root.
const (
	FileName     = "Bookmarks"
	backupName   = "Bookmarks.debwbak" // single rolling recovery copy replaced on each save
	maxDepth     = 128                 // maximum folder nesting depth
	maxJSONDepth = maxDepth*2 + 16     // matching JSON container depth ceiling for encode/validate
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

func stripUTF8BOM(data []byte) []byte {
	return bytes.TrimPrefix(data, utf8BOM)
}

func lowerASCIIIfNeeded(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			return strings.ToLower(s)
		}
	}
	return s
}

// File is one parsed bookmarks document.
type File struct {
	doc       map[string]any
	roots     map[string]any
	maxID     int
	nodeCount int
	seenIDs   map[string]struct{}
	seenGUIDs map[string]struct{}
}

// Parse decodes and validates a single-value Chromium Bookmarks JSON document,
// stripping an optional leading UTF-8 BOM and rejecting trailing data,
// malformed nodes, excessive nesting, or duplicate non-empty node IDs/GUIDs.
// Numbers decode as json.Number so 64-bit Chrome timestamps keep exact digits.
func Parse(data []byte) (*File, error) {
	data = stripUTF8BOM(data)
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("chromebookmarks: parse: %w", err)
	}
	if off := dec.InputOffset(); off < int64(len(data)) && len(bytes.TrimSpace(data[off:])) > 0 {
		return nil, fmt.Errorf("chromebookmarks: trailing content after the JSON document")
	}
	if doc == nil {
		return nil, fmt.Errorf("chromebookmarks: document is not a JSON object")
	}
	for k, v := range doc {
		if k == "roots" {
			continue
		}
		if err := validateJSONDepth(v, 1); err != nil {
			return nil, fmt.Errorf("chromebookmarks: field %q: %w", k, err)
		}
	}
	rootsRaw, ok := doc["roots"]
	if !ok {
		return nil, fmt.Errorf("chromebookmarks: document has no roots")
	}
	roots, ok := rootsRaw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("chromebookmarks: roots is not an object")
	}
	hint := len(data) / 160
	if hint < 64 {
		hint = 64
	}
	maxID, seenIDs, seenGUIDs, err := validateRoots(roots, hint)
	if err != nil {
		return nil, err
	}
	return &File{
		doc:       doc,
		roots:     roots,
		maxID:     maxID,
		nodeCount: len(seenIDs),
		seenIDs:   seenIDs,
		seenGUIDs: seenGUIDs,
	}, nil
}

func (f *File) validate() error {
	if f == nil || f.doc == nil || f.roots == nil {
		return fmt.Errorf("chromebookmarks: document has no roots")
	}
	for k, v := range f.doc {
		if k == "roots" {
			continue
		}
		if err := validateJSONDepth(v, 1); err != nil {
			return fmt.Errorf("chromebookmarks: field %q: %w", k, err)
		}
	}
	hint := f.nodeCount
	if hint < 64 {
		hint = 64
	}
	_, seenIDs, seenGUIDs, err := validateRoots(f.roots, hint)
	if err == nil {
		f.nodeCount = len(seenIDs)
		f.seenIDs = seenIDs
		f.seenGUIDs = seenGUIDs
	}
	return err
}

func validateJSONDepth(v any, depth int) error {
	if depth > maxJSONDepth {
		return fmt.Errorf("JSON nesting exceeds maximum depth %d", maxJSONDepth)
	}
	switch t := v.(type) {
	case map[string]any:
		for _, child := range t {
			if err := validateJSONDepth(child, depth+1); err != nil {
				return err
			}
		}
	case []any:
		for _, elem := range t {
			if err := validateJSONDepth(elem, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateRoots(roots map[string]any, hint int) (int, map[string]struct{}, map[string]struct{}, error) {
	maxID := 0
	seenIDs := make(map[string]struct{}, hint)
	seenGUIDs := make(map[string]struct{}, hint)
	for key, raw := range roots {
		node, ok := raw.(map[string]any)
		if !ok {
			return 0, nil, nil, fmt.Errorf("chromebookmarks: root %q is not an object", key)
		}
		if err := validateNode(node, 0, &maxID, seenIDs, seenGUIDs); err != nil {
			return 0, nil, nil, fmt.Errorf("chromebookmarks: root %q: %w", key, err)
		}
		if TypeOf(node) != "folder" {
			return 0, nil, nil, fmt.Errorf("chromebookmarks: root %q is not a folder", key)
		}
	}
	return maxID, seenIDs, seenGUIDs, nil
}

// validateNode recursively validates node structure, enforces unique non-empty
// node IDs and non-empty GUIDs across the document, enforces maxDepth, and
// tracks the highest numeric ID for nextID.
func validateNode(n map[string]any, depth int, maxID *int, seenIDs, seenGUIDs map[string]struct{}) error {
	if depth > maxDepth {
		return fmt.Errorf("bookmark nesting exceeds maximum depth %d", maxDepth)
	}
	id := strings.TrimSpace(strField(n, "id"))
	if id == "" {
		return fmt.Errorf("node has empty or missing id")
	}
	if _, dup := seenIDs[id]; dup {
		return fmt.Errorf("duplicate node id %q", id)
	}
	seenIDs[id] = struct{}{}
	if v, err := strconv.Atoi(id); err == nil && v > *maxID {
		*maxID = v
	}
	if guid := strings.TrimSpace(strField(n, "guid")); guid != "" {
		normGUID := lowerASCIIIfNeeded(guid)
		if _, dup := seenGUIDs[normGUID]; dup {
			return fmt.Errorf("duplicate node guid %q", guid)
		}
		seenGUIDs[normGUID] = struct{}{}
	}
	nodeJSONDepth := 2 + depth*2
	for k, v := range n {
		if k == "children" {
			continue
		}
		switch v.(type) {
		case map[string]any, []any:
			if err := validateJSONDepth(v, nodeJSONDepth+1); err != nil {
				return fmt.Errorf("node field %q: %w", k, err)
			}
		}
	}
	switch TypeOf(n) {
	case "folder":
		raw, ok := n["children"]
		if !ok {
			return fmt.Errorf("folder node has no children")
		}
		children, ok := raw.([]any)
		if !ok {
			return fmt.Errorf("folder node children is not an array")
		}
		for i, item := range children {
			child, ok := item.(map[string]any)
			if !ok {
				return fmt.Errorf("child %d is not an object", i)
			}
			if err := validateNode(child, depth+1, maxID, seenIDs, seenGUIDs); err != nil {
				return err
			}
		}
		return nil
	case "url":
		if _, ok := n["url"].(string); !ok {
			return fmt.Errorf("url node has no string url")
		}
		return nil
	default:
		return fmt.Errorf("node has unrecognized type %q", TypeOf(n))
	}
}

// Serialize renders the document back to indented JSON with a trailing newline.
func (f *File) Serialize() ([]byte, error) {
	var buf bytes.Buffer
	if f.nodeCount > 0 {
		buf.Grow(f.nodeCount * 220)
	}
	if err := writeIndentedJSON(&buf, f.doc); err != nil {
		return nil, fmt.Errorf("chromebookmarks: serialize: %w", err)
	}
	return buf.Bytes(), nil
}

// Root returns the named root folder node, or nil if absent.
func (f *File) Root(key string) map[string]any {
	node, _ := f.roots[key].(map[string]any)
	return node
}

// EnsureBookmarkBar returns the bookmark_bar root, creating it if missing.
func (f *File) EnsureBookmarkBar() map[string]any {
	if bar := f.Root("bookmark_bar"); bar != nil {
		return bar
	}
	bar := newFolderNodeWithGUID("Bookmarks bar", f.nextID(), f.nextGUID())
	f.roots["bookmark_bar"] = bar
	return bar
}

// ---- node helpers -------------------------------------------------

func strField(n map[string]any, key string) string {
	s, _ := n[key].(string)
	return s
}

// TypeOf returns the node's Chromium type ("url" or "folder").
func TypeOf(n map[string]any) string { return strField(n, "type") }

// NameOf returns the node's display name.
func NameOf(n map[string]any) string { return strField(n, "name") }

// URLOf returns the url node's target URL.
func URLOf(n map[string]any) string { return strField(n, "url") }

// IDOf returns the node's Chromium id string.
func IDOf(n map[string]any) string { return strField(n, "id") }

// SetName renames a node in place.
func SetName(n map[string]any, s string) { n["name"] = s }

// SetURL rewrites a url node's target URL in place.
func SetURL(n map[string]any, s string) { n["url"] = s }

// Children returns the folder's child nodes (nil for url nodes).
func Children(n map[string]any) []map[string]any {
	raw, ok := n["children"].([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if child, ok := item.(map[string]any); ok {
			out = append(out, child)
		}
	}
	return out
}

// AppendChild appends a node to a folder, preserving existing order.
func AppendChild(folder, child map[string]any) {
	raw, _ := folder["children"].([]any)
	folder["children"] = append(raw, child)
}

// FindChildFolder returns the direct child folder with the given name, or nil.
func FindChildFolder(folder map[string]any, name string) map[string]any {
	raw, _ := folder["children"].([]any)
	for _, item := range raw {
		if c, ok := item.(map[string]any); ok && TypeOf(c) == "folder" && NameOf(c) == name {
			return c
		}
	}
	return nil
}

// ChildHasURL reports whether a direct child url node uses url.
func ChildHasURL(folder map[string]any, url string) bool {
	raw, _ := folder["children"].([]any)
	for _, item := range raw {
		if c, ok := item.(map[string]any); ok && TypeOf(c) == "url" && URLOf(c) == url {
			return true
		}
	}
	return false
}

// chromeTime formats t as Chromium's epoch timestamp (microseconds since 1601-01-01).
func chromeTime(t time.Time) string {
	const epochOffsetMicros = 11644473600000000
	return strconv.FormatInt(t.UnixMicro()+epochOffsetMicros, 10)
}

func newGUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("debrowser-%d", time.Now().UnixNano())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func newFolderNode(name, id string) map[string]any {
	return newFolderNodeWithGUID(name, id, newGUID())
}

func newFolderNodeWithGUID(name, id, guid string) map[string]any {
	now := chromeTime(time.Now())
	return map[string]any{
		"children":       []any{},
		"date_added":     now,
		"date_last_used": "0",
		"date_modified":  now,
		"guid":           guid,
		"id":             id,
		"name":           name,
		"type":           "folder",
	}
}

func newURLNode(name, url, id string) map[string]any {
	return newURLNodeWithGUID(name, url, id, newGUID())
}

func newURLNodeWithGUID(name, url, id, guid string) map[string]any {
	return map[string]any{
		"date_added":     chromeTime(time.Now()),
		"date_last_used": "0",
		"guid":           guid,
		"id":             id,
		"name":           name,
		"type":           "url",
		"url":            url,
	}
}

func (f *File) nextGUID() string {
	if f.seenGUIDs == nil {
		f.seenGUIDs = make(map[string]struct{})
	}
	for {
		g := newGUID()
		norm := lowerASCIIIfNeeded(g)
		if _, exists := f.seenGUIDs[norm]; !exists {
			f.seenGUIDs[norm] = struct{}{}
			return g
		}
	}
}

func (f *File) nextID() string {
	if f.seenIDs == nil {
		f.seenIDs = make(map[string]struct{})
	}
	if f.maxID >= 0 && f.maxID < math.MaxInt {
		for f.maxID < math.MaxInt {
			f.maxID++
			id := strconv.Itoa(f.maxID)
			if _, exists := f.seenIDs[id]; !exists {
				f.seenIDs[id] = struct{}{}
				return id
			}
		}
	}
	for cand := 1; cand < math.MaxInt; cand++ {
		id := strconv.Itoa(cand)
		if _, exists := f.seenIDs[id]; !exists {
			f.seenIDs[id] = struct{}{}
			return id
		}
	}
	return newGUID()
}

// NewFolder builds a fresh folder node with a document-unique id and guid.
func (f *File) NewFolder(name string) map[string]any {
	return newFolderNodeWithGUID(name, f.nextID(), f.nextGUID())
}

// NewBookmark builds a fresh url node with a document-unique id and guid.
func (f *File) NewBookmark(name, url string) map[string]any {
	return newURLNodeWithGUID(name, url, f.nextID(), f.nextGUID())
}

// ---- walking & lookup ----------------------------------------------

// FlatBookmark is one url node located inside the document.
type FlatBookmark struct {
	RootKey  string
	NodeID   string
	ParentID string
	Name     string
	URL      string
	Path     []string
}

// FlatFolder is one folder node located inside the document.
type FlatFolder struct {
	RootKey  string
	NodeID   string
	ParentID string
	Name     string
	Path     []string
}

func clonePath(path []string) []string {
	if len(path) == 0 {
		return nil
	}
	return append([]string(nil), path...)
}

func (f *File) walkTree(onBookmark func(FlatBookmark), onFolder func(FlatFolder)) {
	var path []string
	var walk func(rootKey string, folder map[string]any, depth int)
	walk = func(rootKey string, folder map[string]any, depth int) {
		if depth >= maxDepth {
			return
		}
		raw, _ := folder["children"].([]any)
		parentID := strField(folder, "id")
		for _, item := range raw {
			c, ok := item.(map[string]any)
			if !ok {
				continue
			}
			switch TypeOf(c) {
			case "url":
				if onBookmark != nil {
					onBookmark(FlatBookmark{
						RootKey:  rootKey,
						NodeID:   strField(c, "id"),
						ParentID: parentID,
						Name:     NameOf(c),
						URL:      URLOf(c),
						Path:     clonePath(path),
					})
				}
			case "folder":
				if onFolder != nil {
					onFolder(FlatFolder{
						RootKey:  rootKey,
						NodeID:   strField(c, "id"),
						ParentID: parentID,
						Name:     NameOf(c),
						Path:     clonePath(path),
					})
				}
				path = append(path, NameOf(c))
				walk(rootKey, c, depth+1)
				path = path[:len(path)-1]
			}
		}
	}
	for key, raw := range f.roots {
		if root, ok := raw.(map[string]any); ok {
			walk(key, root, 0)
		}
	}
}

// IndexedNode records a node's direct references and location within a File.
type IndexedNode struct {
	Node    map[string]any
	Parent  map[string]any
	RootKey string
	Path    []string
}

// BuildIndex performs a single O(N) walk of the document (bounded by maxDepth)
// and maps every non-empty node id to its node, parent, rootKey, and path.
func (f *File) BuildIndex() map[string]IndexedNode {
	hint := f.nodeCount
	if hint < 16 {
		hint = 16
	}
	idx := make(map[string]IndexedNode, hint)
	var walk func(rootKey string, folder map[string]any, path []string, depth int)
	walk = func(rootKey string, folder map[string]any, path []string, depth int) {
		if depth >= maxDepth {
			return
		}
		raw, _ := folder["children"].([]any)
		// Snapshot the path once per folder so all direct children share one
		// immutable slice instead of allocating per bookmark.
		sharedPath := clonePath(path)
		for _, item := range raw {
			c, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if id := strField(c, "id"); id != "" {
				idx[id] = IndexedNode{
					Node:    c,
					Parent:  folder,
					RootKey: rootKey,
					Path:    sharedPath,
				}
			}
			if TypeOf(c) == "folder" {
				nextPath := make([]string, len(sharedPath)+1)
				copy(nextPath, sharedPath)
				nextPath[len(sharedPath)] = NameOf(c)
				walk(rootKey, c, nextPath, depth+1)
			}
		}
	}
	for key, raw := range f.roots {
		root, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if id := strField(root, "id"); id != "" {
			idx[id] = IndexedNode{
				Node:    root,
				Parent:  nil,
				RootKey: key,
				Path:    nil,
			}
		}
		walk(key, root, nil, 0)
	}
	return idx
}

// WalkBookmarks visits every url node in every root.
func (f *File) WalkBookmarks(fn func(FlatBookmark)) { f.walkTree(fn, nil) }

// WalkFolders visits every folder node below the roots.
func (f *File) WalkFolders(fn func(FlatFolder)) { f.walkTree(nil, fn) }

// CountBookmarks returns the number of url nodes in the document.
func (f *File) CountBookmarks() int {
	count := 0
	f.WalkBookmarks(func(FlatBookmark) { count++ })
	return count
}

// Locate finds a node by id and reports the folder-name path from its root to its parent.
func (f *File) Locate(id string) (node, parent map[string]any, rootKey string, path []string, ok bool) {
	if id == "" {
		return nil, nil, "", nil, false
	}
	for key, raw := range f.roots {
		root, isMap := raw.(map[string]any)
		if !isMap {
			continue
		}
		if strField(root, "id") == id {
			return root, nil, key, nil, true
		}
		if n, p, foundPath := locateInFolder(root, id, nil, 0); n != nil {
			return n, p, key, foundPath, true
		}
	}
	return nil, nil, "", nil, false
}

func locateInFolder(folder map[string]any, id string, path []string, depth int) (node, parent map[string]any, foundPath []string) {
	if depth >= maxDepth {
		return nil, nil, nil
	}
	raw, _ := folder["children"].([]any)
	for _, item := range raw {
		c, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if strField(c, "id") == id {
			return c, folder, clonePath(path)
		}
		if TypeOf(c) == "folder" {
			next := append(path, NameOf(c))
			if n, p, fp := locateInFolder(c, id, next, depth+1); n != nil {
				return n, p, fp
			}
		}
	}
	return nil, nil, nil
}

// RemoveFromParent detaches node from its parent folder.
func RemoveFromParent(parent, node map[string]any) bool {
	raw, _ := parent["children"].([]any)
	targetID := strField(node, "id")
	for i, item := range raw {
		c, ok := item.(map[string]any)
		if !ok {
			continue
		}
		same := (targetID != "" && strField(c, "id") == targetID) ||
			(targetID == "" && TypeOf(c) == TypeOf(node) && NameOf(c) == NameOf(node) && URLOf(c) == URLOf(node))
		if same {
			parent["children"] = append(raw[:i:i], raw[i+1:]...)
			return true
		}
	}
	return false
}

// ---- file IO --------------------------------------------------------

// ErrNotChromium reports that a profile's Bookmarks file cannot be confirmed
// as Chromium's native format (for strict Load, notably when the file is absent).
var ErrNotChromium = errors.New("chromebookmarks: cannot confirm Chromium bookmarks format")

const (
	maxBookmarksFileBytes  = 32 << 20
	maxLocalStateFileBytes = 8 << 20
)

func openRegularFile(path string, maxBytes int64) (*os.File, int64, error) {
	reparse, err := winfs.IsReparsePoint(path)
	if err != nil {
		return nil, 0, err
	}
	if reparse {
		return nil, 0, fmt.Errorf("chromebookmarks: refusing symlink or reparse point %s", filepath.Base(path))
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, 0, err
	}
	if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return nil, 0, fmt.Errorf("chromebookmarks: refusing symlink %s", filepath.Base(path))
	}
	if !info.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("chromebookmarks: refusing non-regular file %s", filepath.Base(path))
	}
	if info.Size() > maxBytes {
		return nil, 0, fmt.Errorf("chromebookmarks: %s exceeds maximum size of %d bytes", filepath.Base(path), maxBytes)
	}
	fh, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	fi, err := fh.Stat()
	if err != nil {
		_ = fh.Close()
		return nil, 0, err
	}
	if !os.SameFile(info, fi) {
		_ = fh.Close()
		return nil, 0, fmt.Errorf("chromebookmarks: %s changed while opening", filepath.Base(path))
	}
	if !fi.Mode().IsRegular() {
		_ = fh.Close()
		return nil, 0, fmt.Errorf("chromebookmarks: refusing non-regular file %s", filepath.Base(path))
	}
	if fi.Size() > maxBytes {
		_ = fh.Close()
		return nil, 0, fmt.Errorf("chromebookmarks: %s exceeds maximum size of %d bytes", filepath.Base(path), maxBytes)
	}
	return fh, fi.Size(), nil
}

func readRegularFile(path string, maxBytes int64) ([]byte, error) {
	fh, size, err := openRegularFile(path, maxBytes)
	if err != nil {
		return nil, err
	}
	defer func() { _ = fh.Close() }()
	buf := bytes.NewBuffer(make([]byte, 0, size+1))
	if _, err := io.Copy(buf, io.LimitReader(fh, maxBytes+1)); err != nil {
		return nil, err
	}
	if int64(buf.Len()) > maxBytes {
		return nil, fmt.Errorf("chromebookmarks: %s exceeds maximum size of %d bytes", filepath.Base(path), maxBytes)
	}
	return buf.Bytes(), nil
}

func openRegularBookmarksFile(path string) (*os.File, int64, error) {
	return openRegularFile(path, maxBookmarksFileBytes)
}

func readRegularBookmarksFile(path string) ([]byte, error) {
	return readRegularFile(path, maxBookmarksFileBytes)
}

func loadFile(profileDir string, allowMissing bool) (*File, error) {
	data, err := readRegularBookmarksFile(filepath.Join(profileDir, FileName))
	if errors.Is(err, os.ErrNotExist) {
		if allowMissing {
			return EmptyFile(), nil
		}
		return nil, fmt.Errorf("%w: %s does not exist", ErrNotChromium, FileName)
	}
	if err != nil {
		return nil, fmt.Errorf("chromebookmarks: read %s: %w", FileName, err)
	}
	return Parse(data)
}

// Load reads and validates the profile's Bookmarks file, returning ErrNotChromium
// if absent so callers never blindly invent or overwrite an unconfirmed file.
func Load(profileDir string) (*File, error) { return loadFile(profileDir, false) }

// LoadOrEmpty reads and validates the profile's Bookmarks file, returning
// EmptyFile when absent (a freshly used profile) while still failing on corruption.
func LoadOrEmpty(profileDir string) (*File, error) { return loadFile(profileDir, true) }

// EmptyFile returns a fresh, empty bookmarks document with standard Chromium roots.
func EmptyFile() *File {
	bar := newFolderNode("Bookmarks bar", "1")
	other := newFolderNode("Other bookmarks", "2")
	synced := newFolderNode("Mobile bookmarks", "3")
	roots := map[string]any{
		"bookmark_bar": bar,
		"other":        other,
		"synced":       synced,
	}
	return &File{
		doc:       map[string]any{"roots": roots, "version": 1},
		roots:     roots,
		maxID:     3,
		nodeCount: 3,
		seenIDs: map[string]struct{}{
			"1": {},
			"2": {},
			"3": {},
		},
		seenGUIDs: map[string]struct{}{
			lowerASCIIIfNeeded(strField(bar, "guid")):    {},
			lowerASCIIIfNeeded(strField(other, "guid")):  {},
			lowerASCIIIfNeeded(strField(synced, "guid")): {},
		},
	}
}

type profileRefLock struct {
	mu   sync.Mutex
	refs int
}

var (
	profileLocksMu sync.Mutex
	profileLocks   = map[string]*profileRefLock{}
)

func profileLockCount() int {
	profileLocksMu.Lock()
	defer profileLocksMu.Unlock()
	return len(profileLocks)
}

func canonicalProfileLockKey(profileDir string) string {
	abs, err := filepath.Abs(profileDir)
	if err != nil {
		abs = profileDir
	}
	abs = filepath.Clean(abs)
	if resolved, rerr := winfs.ResolveFinalPath(abs); rerr == nil && resolved != "" {
		abs = resolved
	} else {
		// Walk up to the deepest existing ancestor so non-existent leaf paths under
		// symlinks or junctions still canonicalize to the same lock key.
		var tail []string
		cur := abs
		for {
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			tail = append(tail, filepath.Base(cur))
			cur = parent
			if resolved, perr := winfs.ResolveFinalPath(cur); perr == nil && resolved != "" {
				parts := make([]string, 0, 1+len(tail))
				parts = append(parts, resolved)
				for i := len(tail) - 1; i >= 0; i-- {
					parts = append(parts, tail[i])
				}
				abs = filepath.Join(parts...)
				break
			}
		}
	}
	comp := winfs.ComparablePath(abs)
	if runtime.GOOS == "windows" {
		return strings.ToLower(comp)
	}
	return comp
}

// LockProfile serializes bookmark file operations for one profile directory.
// Entries are reference-counted and deleted once no holder or waiter remains.
func LockProfile(profileDir string) func() {
	key := canonicalProfileLockKey(profileDir)

	profileLocksMu.Lock()
	entry := profileLocks[key]
	if entry == nil {
		entry = &profileRefLock{}
		profileLocks[key] = entry
	}
	entry.refs++
	profileLocksMu.Unlock()

	entry.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			entry.mu.Unlock()
			profileLocksMu.Lock()
			entry.refs--
			if entry.refs == 0 {
				delete(profileLocks, key)
			}
			profileLocksMu.Unlock()
		})
	}
}

// Save validates and serializes f, stages it to an fsynced same-directory temp
// file, updates the rolling Bookmarks.debwbak recovery copy, and atomically
// renames the staged file over Bookmarks.
func writeStagingFunc(dir, pattern string, syncFile bool, writeFn func(w io.Writer) error) (string, error) {
	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", fmt.Errorf("chromebookmarks: create temp file: %w", err)
	}
	tmpName := tmp.Name()
	keep := false
	defer func() {
		if !keep {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	bw := bufio.NewWriterSize(tmp, 64<<10)
	if err := writeFn(bw); err != nil {
		return "", err
	}
	if err := bw.Flush(); err != nil {
		return "", fmt.Errorf("chromebookmarks: write temp file: %w", err)
	}
	if syncFile {
		if err := tmp.Sync(); err != nil {
			return "", fmt.Errorf("chromebookmarks: sync temp file: %w", err)
		}
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("chromebookmarks: close temp file: %w", err)
	}
	keep = true
	return tmpName, nil
}

func copyFileAtomic(dir, srcPath, dstPath string) error {
	fh, _, err := openRegularBookmarksFile(srcPath)
	if err != nil {
		return err
	}
	defer func() { _ = fh.Close() }()
	staged, err := writeStagingFunc(dir, "Bookmarks.stage-*", false, func(w io.Writer) error {
		n, err := io.Copy(w, io.LimitReader(fh, maxBookmarksFileBytes+1))
		if err != nil {
			return fmt.Errorf("chromebookmarks: copy recovery file: %w", err)
		}
		if n > maxBookmarksFileBytes {
			return fmt.Errorf("chromebookmarks: %s exceeds maximum size of %d bytes", filepath.Base(srcPath), maxBookmarksFileBytes)
		}
		return nil
	})
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(staged) }()
	if err := winfs.RenameWithRetry(staged, dstPath); err != nil {
		return fmt.Errorf("chromebookmarks: replace %s: %w", filepath.Base(dstPath), err)
	}
	return nil
}

func Save(profileDir string, f *File) error {
	if err := f.validate(); err != nil {
		return fmt.Errorf("chromebookmarks: refusing to write invalid document: %w", err)
	}
	// Drop any stale Chromium checksum so Chromium recomputes it on next load
	// instead of rejecting the externally edited file as tampered.
	prevChecksum, hadChecksum := f.doc["checksum"]
	delete(f.doc, "checksum")
	restoreChecksum := true
	defer func() {
		if restoreChecksum && hadChecksum {
			f.doc["checksum"] = prevChecksum
		}
	}()

	target := filepath.Join(profileDir, FileName)
	backupPath := filepath.Join(profileDir, backupName)

	staged, err := writeStagingFunc(profileDir, "Bookmarks.tmp-*", true, func(w io.Writer) error {
		lw := &limitWriter{w: w, remaining: maxBookmarksFileBytes}
		if err := writeIndentedJSON(lw, f.doc); err != nil {
			return fmt.Errorf("chromebookmarks: serialize: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(staged) }()

	if err := copyFileAtomic(profileDir, target, backupPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("chromebookmarks: write recovery copy: %w", err)
	}

	if err := winfs.RenameWithRetry(staged, target); err != nil {
		return fmt.Errorf("chromebookmarks: replace bookmarks file: %w", err)
	}
	restoreChecksum = false
	// Best-effort directory fsync for crash durability; ignore errors on
	// platforms/filesystems that do not support syncing a directory handle.
	if dir, err := os.Open(profileDir); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

type limitWriter struct {
	w         io.Writer
	remaining int64
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > l.remaining {
		return 0, fmt.Errorf("Bookmarks exceeds maximum size of %d bytes", maxBookmarksFileBytes)
	}
	n, err := l.w.Write(p)
	l.remaining -= int64(n)
	return n, err
}
