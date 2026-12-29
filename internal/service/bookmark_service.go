package service

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"sort"
	"strings"
	"sync"

	"github.com/KPP69/DeBrowser/internal/chromebookmarks"
	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/store"
)

// BookmarkService manages the SQLite bookmark library and stopped-profile
// Chromium Bookmarks files. The two data sets are independent.
type BookmarkService struct {
	store     *store.Store
	ownsStore bool
	instances *InstanceService
	log       *slog.Logger
	Auditor   *logging.System

	sessMu    sync.Mutex
	sessions  map[string]*bookmarkSearchSession
	sessOrder []string
}

// NewBookmarkService creates a BookmarkService owning its own *store.Store.
func NewBookmarkService(db *database.DB, instances *InstanceService, logger *slog.Logger) *BookmarkService {
	s := NewBookmarkServiceWithStore(store.New(db), instances, logger)
	s.ownsStore = true
	return s
}

// NewBookmarkServiceWithStore creates a BookmarkService backed by a shared *store.Store.
func NewBookmarkServiceWithStore(st *store.Store, instances *InstanceService, logger *slog.Logger) *BookmarkService {
	if logger == nil {
		logger = slog.Default()
	}
	return &BookmarkService{
		store:     st,
		instances: instances,
		log:       logger,
		sessions:  map[string]*bookmarkSearchSession{},
	}
}

// ---- library --------------------------------------------------------

// CreateLibraryNodeInput describes a bookmark or folder to add to the library.
type CreateLibraryNodeInput struct {
	Kind     string  `json:"kind"`
	Name     string  `json:"name"`
	URL      string  `json:"url"`
	ParentID *string `json:"parentId"`
}

// UpdateLibraryNodeInput describes edits or a reparenting move for a library node.
type UpdateLibraryNodeInput struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	URL      string  `json:"url"`
	ParentID *string `json:"parentId"`
}

// ListLibrary returns all library nodes in stable order; the caller assembles the tree.
func (s *BookmarkService) ListLibrary() ([]model.BookmarkNode, error) {
	c, cancel := ctx()
	defer cancel()
	return s.store.ListBookmarkNodes(c)
}

func validateLibraryURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("网址格式无效，必须是完整的 http 或 https 网址")
	}
	return nil
}

func libraryIndex(nodes []model.BookmarkNode) (byID map[string]model.BookmarkNode, children map[string][]model.BookmarkNode) {
	byID = make(map[string]model.BookmarkNode, len(nodes))
	children = make(map[string][]model.BookmarkNode)
	for _, n := range nodes {
		byID[n.ID] = n
		key := parentKey(n.ParentID)
		children[key] = append(children[key], n)
	}
	return byID, children
}

func parentKey(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// checkParent verifies parentID points to an existing folder and walks ancestors
// with a visited set to preserve the library DAG (preventing cycles and guarding
// against any pre-existing corrupt cycle in storage).
func checkParent(byID map[string]model.BookmarkNode, parentID *string, selfID string) error {
	if parentID == nil {
		return nil
	}
	parent, ok := byID[*parentID]
	if !ok {
		return fmt.Errorf("所选文件夹不存在")
	}
	if parent.Kind != model.BookmarkKindFolder {
		return fmt.Errorf("所选上级不是文件夹")
	}
	visited := make(map[string]bool)
	for cur := parent; ; {
		if (selfID != "" && cur.ID == selfID) || visited[cur.ID] {
			return fmt.Errorf("不能将文件夹移动到它自身或其子文件夹中")
		}
		visited[cur.ID] = true
		if cur.ParentID == nil {
			return nil
		}
		next, ok := byID[*cur.ParentID]
		if !ok {
			return nil
		}
		cur = next
	}
}

func nextSortOrder(siblings []model.BookmarkNode) int {
	maxOrder := -1
	for _, n := range siblings {
		if n.SortOrder > maxOrder {
			maxOrder = n.SortOrder
		}
	}
	return maxOrder + 1
}

// withLibraryTx runs library DAG checks, sort-order assignment, and mutations
// inside a single SQLite transaction against a consistent node snapshot.
func (s *BookmarkService) withLibraryTx(fn func(c context.Context, tx *store.Store, byID map[string]model.BookmarkNode, children map[string][]model.BookmarkNode) error) error {
	c, cancel := ctx()
	defer cancel()
	return s.store.WithTx(c, func(tx *store.Store) error {
		nodes, err := tx.ListBookmarkNodes(c)
		if err != nil {
			return err
		}
		byID, children := libraryIndex(nodes)
		return fn(c, tx, byID, children)
	})
}

// CreateLibraryNode adds a bookmark or folder to the SQLite library.
func (s *BookmarkService) CreateLibraryNode(operationID string, input CreateLibraryNodeInput) (model.BookmarkNode, error) {
	op := beginOp(s.Auditor, operationID, "书签管理", "bookmark.library_create", "bookmark_node", "")
	node, err := s.createLibraryNode(input)
	finishOp(op, err)
	return node, err
}

func (s *BookmarkService) createLibraryNode(input CreateLibraryNodeInput) (model.BookmarkNode, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return model.BookmarkNode{}, fmt.Errorf("名称不能为空")
	}
	if input.Kind != model.BookmarkKindBookmark && input.Kind != model.BookmarkKindFolder {
		return model.BookmarkNode{}, fmt.Errorf("书签类型无效")
	}
	nodeURL := ""
	if input.Kind == model.BookmarkKindBookmark {
		if err := validateLibraryURL(input.URL); err != nil {
			return model.BookmarkNode{}, err
		}
		nodeURL = strings.TrimSpace(input.URL)
	}
	var created model.BookmarkNode
	err := s.withLibraryTx(func(c context.Context, tx *store.Store, byID map[string]model.BookmarkNode, children map[string][]model.BookmarkNode) error {
		if err := checkParent(byID, input.ParentID, ""); err != nil {
			return err
		}
		var err error
		created, err = tx.CreateBookmarkNode(c, model.BookmarkNode{
			Kind:      input.Kind,
			Name:      name,
			URL:       nodeURL,
			ParentID:  input.ParentID,
			SortOrder: nextSortOrder(children[parentKey(input.ParentID)]),
		})
		return err
	})
	return created, err
}

// UpdateLibraryNode renames, retargets, or moves a library node.
func (s *BookmarkService) UpdateLibraryNode(operationID string, input UpdateLibraryNodeInput) (model.BookmarkNode, error) {
	op := beginOp(s.Auditor, operationID, "书签管理", "bookmark.library_update", "bookmark_node", input.ID)
	node, err := s.updateLibraryNode(input)
	finishOp(op, err)
	return node, err
}

func (s *BookmarkService) updateLibraryNode(input UpdateLibraryNodeInput) (model.BookmarkNode, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return model.BookmarkNode{}, fmt.Errorf("名称不能为空")
	}
	var updated model.BookmarkNode
	err := s.withLibraryTx(func(c context.Context, tx *store.Store, byID map[string]model.BookmarkNode, children map[string][]model.BookmarkNode) error {
		node, ok := byID[input.ID]
		if !ok {
			return fmt.Errorf("书签或文件夹不存在")
		}
		if err := checkParent(byID, input.ParentID, input.ID); err != nil {
			return err
		}
		node.Name = name
		if node.Kind == model.BookmarkKindBookmark {
			if err := validateLibraryURL(input.URL); err != nil {
				return err
			}
			node.URL = strings.TrimSpace(input.URL)
		}
		if parentKey(node.ParentID) != parentKey(input.ParentID) {
			node.SortOrder = nextSortOrder(children[parentKey(input.ParentID)])
		}
		node.ParentID = input.ParentID
		var err error
		updated, err = tx.UpdateBookmarkNode(c, node)
		return err
	})
	return updated, err
}

// DeleteLibraryNodes removes the selected library nodes and any descendant subtrees.
func (s *BookmarkService) DeleteLibraryNodes(operationID string, ids []string) (int, error) {
	op := beginOp(s.Auditor, operationID, "书签管理", "bookmark.library_delete", "bookmark_node", "")
	count, err := s.deleteLibraryNodes(ids)
	finishOp(op, err)
	return count, err
}

func (s *BookmarkService) deleteLibraryNodes(ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, fmt.Errorf("没有选择要删除的书签或文件夹")
	}
	deleted := 0
	err := s.withLibraryTx(func(c context.Context, tx *store.Store, byID map[string]model.BookmarkNode, children map[string][]model.BookmarkNode) error {
		seen := map[string]bool{}
		var ordered []string
		var collect func(id string) error
		collect = func(id string) error {
			if seen[id] {
				return nil
			}
			node, ok := byID[id]
			if !ok {
				return fmt.Errorf("书签或文件夹不存在")
			}
			seen[id] = true
			for _, child := range children[node.ID] {
				if err := collect(child.ID); err != nil {
					return err
				}
			}
			ordered = append(ordered, id)
			return nil
		}
		for _, id := range ids {
			if err := collect(id); err != nil {
				return err
			}
		}
		for _, id := range ordered {
			if err := tx.DeleteBookmarkNode(c, id); err != nil {
				return err
			}
		}
		deleted = len(ordered)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return deleted, nil
}

// ReorderLibrary persists the child ordering under one folder (or root when parentID is nil).
func (s *BookmarkService) ReorderLibrary(operationID string, parentID *string, orderedIDs []string) error {
	op := beginOp(s.Auditor, operationID, "书签管理", "bookmark.library_reorder", "bookmark_node", "")
	err := s.reorderLibrary(parentID, orderedIDs)
	finishOp(op, err)
	return err
}

func (s *BookmarkService) reorderLibrary(parentID *string, orderedIDs []string) error {
	return s.withLibraryTx(func(c context.Context, tx *store.Store, byID map[string]model.BookmarkNode, children map[string][]model.BookmarkNode) error {
		siblings := children[parentKey(parentID)]
		if len(orderedIDs) != len(siblings) {
			return fmt.Errorf("排序列表不完整，请刷新后重试")
		}
		seen := make(map[string]bool, len(orderedIDs))
		for i, id := range orderedIDs {
			if seen[id] {
				return fmt.Errorf("排序列表中存在重复项")
			}
			seen[id] = true
			node, ok := byID[id]
			if !ok {
				return fmt.Errorf("书签或文件夹不存在")
			}
			if parentKey(node.ParentID) != parentKey(parentID) {
				return fmt.Errorf("排序的书签或文件夹不属于同一层级")
			}
			node.SortOrder = i
			if _, err := tx.UpdateBookmarkNode(c, node); err != nil {
				return err
			}
		}
		return nil
	})
}

// ---- sync to instances ----------------------------------------------

// SyncInstanceResult reports the outcome of syncing library bookmarks to one instance.
type SyncInstanceResult struct {
	InstanceID   string `json:"instanceId"`
	InstanceName string `json:"instanceName"`
	Status       string `json:"status"` // "success", "failed", or "skipped"
	Added        int    `json:"added"`
	Skipped      int    `json:"skipped"`
	Reason       string `json:"reason"`
}

// SyncBookmarksResult aggregates per-instance results from SyncBookmarks.
type SyncBookmarksResult struct {
	Instances        []SyncInstanceResult `json:"instances"`
	SuccessInstances int                  `json:"successInstances"`
	FailedInstances  int                  `json:"failedInstances"`
	SkippedInstances int                  `json:"skippedInstances"`
	AddedBookmarks   int                  `json:"addedBookmarks"`
	SkippedBookmarks int                  `json:"skippedBookmarks"`
	FailedBookmarks  int                  `json:"failedBookmarks"`
}

// SyncBookmarks copies the selected library nodes (with folder subtrees) into
// each target instance's bookmark bar. Instances are processed independently
// under their stop-gate locks; running or unconfirmed instances are skipped.
func (s *BookmarkService) SyncBookmarks(operationID string, nodeIDs []string, instanceIDs []string) (SyncBookmarksResult, error) {
	op := beginOp(s.Auditor, operationID, "书签管理", "bookmark.sync", "browser_instance", "")
	result, err := s.syncBookmarks(nodeIDs, instanceIDs)
	finishOp(op, err)
	return result, err
}

func (s *BookmarkService) syncBookmarks(nodeIDs []string, instanceIDs []string) (SyncBookmarksResult, error) {
	result := SyncBookmarksResult{Instances: []SyncInstanceResult{}}
	if len(nodeIDs) == 0 {
		return result, fmt.Errorf("没有选择要同步的书签")
	}
	if len(instanceIDs) == 0 {
		return result, fmt.Errorf("没有选择目标实例")
	}
	c, cancel := ctx()
	defer cancel()
	nodes, err := s.store.ListBookmarkNodes(c)
	if err != nil {
		return result, err
	}
	byID, children := libraryIndex(nodes)
	selected := make(map[string]bool, len(nodeIDs))
	for _, id := range nodeIDs {
		if _, ok := byID[id]; !ok {
			return result, fmt.Errorf("书签或文件夹不存在")
		}
		selected[id] = true
	}
	// Keep only top-most selected nodes so a child inside a selected folder
	// travels once with its ancestor instead of being duplicated at root level.
	var tops []model.BookmarkNode
	for _, n := range nodes {
		if !selected[n.ID] {
			continue
		}
		covered := false
		visited := map[string]bool{n.ID: true}
		for p := n.ParentID; p != nil; {
			if visited[*p] {
				break
			}
			visited[*p] = true
			if selected[*p] {
				covered = true
				break
			}
			parent, ok := byID[*p]
			if !ok {
				break
			}
			p = parent.ParentID
		}
		if !covered {
			tops = append(tops, n)
		}
	}
	sort.SliceStable(tops, func(i, j int) bool { return tops[i].SortOrder < tops[j].SortOrder })

	// If any selected nodes are unreachable from tops (pure selected cycles),
	// break each cycle deterministically by keeping the lexicographically
	// smallest selected ID in that cycle as a top root.
	reached := make(map[string]bool)
	var markReachable func(id string)
	markReachable = func(id string) {
		if reached[id] {
			return
		}
		reached[id] = true
		for _, child := range children[id] {
			markReachable(child.ID)
		}
	}
	for _, top := range tops {
		markReachable(top.ID)
	}
	var unreachedIDs []string
	for id := range selected {
		if !reached[id] {
			unreachedIDs = append(unreachedIDs, id)
		}
	}
	sort.Strings(unreachedIDs)
	for _, startID := range unreachedIDs {
		if reached[startID] {
			continue
		}
		seen := make(map[string]bool)
		curID := startID
		var cycleEntry string
		for {
			if seen[curID] {
				cycleEntry = curID
				break
			}
			seen[curID] = true
			node, ok := byID[curID]
			if !ok || node.ParentID == nil {
				break
			}
			curID = *node.ParentID
		}
		chosenID := startID
		if cycleEntry != "" {
			minID := ""
			cur := cycleEntry
			for {
				if selected[cur] && (minID == "" || cur < minID) {
					minID = cur
				}
				node, ok := byID[cur]
				if !ok || node.ParentID == nil {
					break
				}
				cur = *node.ParentID
				if cur == cycleEntry {
					break
				}
			}
			if minID != "" {
				chosenID = minID
			}
		}
		tops = append(tops, byID[chosenID])
		markReachable(chosenID)
	}

	totalBookmarks := countLibraryBookmarks(tops, children)
	seenInst := make(map[string]bool, len(instanceIDs))
	for _, instanceID := range instanceIDs {
		if seenInst[instanceID] {
			continue
		}
		seenInst[instanceID] = true
		one := s.syncToInstance(instanceID, tops, children)
		result.Instances = append(result.Instances, one)
		switch one.Status {
		case "success":
			result.SuccessInstances++
			result.AddedBookmarks += one.Added
		case "failed":
			result.FailedInstances++
			failed := totalBookmarks - one.Skipped
			if failed < 0 {
				failed = 0
			}
			result.FailedBookmarks += failed
		default:
			result.SkippedInstances++
		}
		result.SkippedBookmarks += one.Skipped
	}
	return result, nil
}

func countLibraryBookmarks(tops []model.BookmarkNode, children map[string][]model.BookmarkNode) int {
	count := 0
	visited := make(map[string]bool)
	var walk func(node model.BookmarkNode)
	walk = func(node model.BookmarkNode) {
		if visited[node.ID] {
			return
		}
		visited[node.ID] = true
		if node.Kind == model.BookmarkKindFolder {
			for _, child := range children[node.ID] {
				walk(child)
			}
			return
		}
		count++
	}
	for _, top := range tops {
		walk(top)
	}
	return count
}

// syncToInstance acquires the instance stop-gate lock before the profile lock
// so the browser cannot launch while Bookmarks is read, written, and verified.
func (s *BookmarkService) syncToInstance(instanceID string, tops []model.BookmarkNode, children map[string][]model.BookmarkNode) SyncInstanceResult {
	unlock, inst, dir, gate, err := s.instances.lockBookmarkAccess(instanceID)
	if unlock != nil {
		defer unlock()
	}
	res := SyncInstanceResult{InstanceID: instanceID, InstanceName: inst.Name}
	if err != nil {
		res.Status, res.Reason = "failed", err.Error()
		return res
	}
	switch gate {
	case BookmarkGateRunning:
		res.Status, res.Reason = "skipped", "实例正在运行，请先关闭浏览器后再同步"
		return res
	case BookmarkGateUnknown:
		res.Status, res.Reason = "skipped", "实例运行状态无法确认，已跳过以保护书签数据"
		return res
	}
	pdir, rerr := bookmarkProfileDirForWrite(dir)
	if rerr != nil {
		res.Status, res.Reason = "failed", "无法确定该实例实际的书签目录（浏览器配置无效）"
		return res
	}
	profileUnlock := chromebookmarks.LockProfile(pdir)
	defer profileUnlock()
	loaded, err := chromebookmarks.LoadOrEmpty(pdir)
	if err != nil {
		res.Status, res.Reason = "failed", "无法确认该实例的书签格式或书签文件不可读（格式不支持或已损坏）"
		return res
	}
	initialCount := loaded.CountBookmarks()
	bar := loaded.Root("bookmark_bar")
	dirty := false
	if bar == nil {
		bar = loaded.EnsureBookmarkBar()
		dirty = true
	}
	visited := make(map[string]bool)
	folderIdx := make(map[string]*folderChildrenIndex)
	for _, top := range tops {
		s.addLibraryNode(loaded, bar, top, children, visited, folderIdx, &dirty, &res)
	}
	if !dirty {
		res.Status = "success"
		return res
	}
	if err := chromebookmarks.Save(pdir, loaded); err != nil {
		res.Added = 0
		res.Status, res.Reason = "failed", "写入书签文件失败："+err.Error()
		return res
	}
	verify, err := chromebookmarks.Load(pdir)
	if err != nil || verify.CountBookmarks() != initialCount+res.Added {
		res.Added = 0
		res.Status, res.Reason = "failed", "写入后验证失败，书签可能未完整保存"
		return res
	}
	res.Status = "success"
	return res
}

type folderChildrenIndex struct {
	folders map[string]map[string]any
	urls    map[string]struct{}
}

func getFolderChildrenIndex(cache map[string]*folderChildrenIndex, folder map[string]any) *folderChildrenIndex {
	id := chromebookmarks.IDOf(folder)
	if id != "" {
		if idx, ok := cache[id]; ok {
			return idx
		}
	}
	children := chromebookmarks.Children(folder)
	idx := &folderChildrenIndex{
		folders: make(map[string]map[string]any),
		urls:    make(map[string]struct{}, len(children)),
	}
	for _, c := range children {
		switch chromebookmarks.TypeOf(c) {
		case "folder":
			name := chromebookmarks.NameOf(c)
			if _, exists := idx.folders[name]; !exists {
				idx.folders[name] = c
			}
		case "url":
			idx.urls[chromebookmarks.URLOf(c)] = struct{}{}
		}
	}
	if id != "" {
		cache[id] = idx
	}
	return idx
}

func (s *BookmarkService) addLibraryNode(
	file *chromebookmarks.File,
	target map[string]any,
	node model.BookmarkNode,
	children map[string][]model.BookmarkNode,
	visited map[string]bool,
	folderCache map[string]*folderChildrenIndex,
	dirty *bool,
	res *SyncInstanceResult,
) {
	if visited[node.ID] {
		return
	}
	visited[node.ID] = true
	defer delete(visited, node.ID)
	idx := getFolderChildrenIndex(folderCache, target)
	if node.Kind == model.BookmarkKindFolder {
		folder := idx.folders[node.Name]
		if folder == nil {
			folder = file.NewFolder(node.Name)
			chromebookmarks.AppendChild(target, folder)
			idx.folders[node.Name] = folder
			*dirty = true
		}
		for _, child := range children[node.ID] {
			s.addLibraryNode(file, folder, child, children, visited, folderCache, dirty, res)
		}
		return
	}
	if _, exists := idx.urls[node.URL]; exists {
		res.Skipped++
		return
	}
	chromebookmarks.AppendChild(target, file.NewBookmark(node.Name, node.URL))
	idx.urls[node.URL] = struct{}{}
	*dirty = true
	res.Added++
}

// ImportBookmarksResult reports how many items were imported from an instance into the library.
type ImportBookmarksResult struct {
	AddedBookmarks   int `json:"addedBookmarks"`
	AddedFolders     int `json:"addedFolders"`
	SkippedBookmarks int `json:"skippedBookmarks"`
}

// ImportFromInstance reads a stopped instance's Chromium Bookmarks file
// (bookmark_bar, other, and synced) and merges valid http/https bookmarks and folders
// into the SQLite bookmark library, skipping duplicates at the same level.
func (s *BookmarkService) ImportFromInstance(operationID string, instanceID string) (ImportBookmarksResult, error) {
	op := beginOp(s.Auditor, operationID, "书签管理", "bookmark.import_instance", "browser_instance", instanceID)
	res, err := s.importFromInstance(instanceID)
	finishOp(op, err)
	return res, err
}

func (s *BookmarkService) importFromInstance(instanceID string) (ImportBookmarksResult, error) {
	var res ImportBookmarksResult
	if strings.TrimSpace(instanceID) == "" {
		return res, fmt.Errorf("请选择要导入书签的实例")
	}
	unlock, _, dir, gate, err := s.instances.lockBookmarkAccess(instanceID)
	if unlock != nil {
		defer unlock()
	}
	if err != nil {
		return res, err
	}
	switch gate {
	case BookmarkGateRunning:
		return res, fmt.Errorf("实例正在运行，请先关闭浏览器后再导入")
	case BookmarkGateUnknown:
		return res, fmt.Errorf("实例运行状态无法确认，已取消导入以保护书签数据")
	}
	pdir, rerr := bookmarkProfileDir(dir)
	if rerr != nil {
		return res, fmt.Errorf("该实例尚未生成浏览器书签目录，无法导入")
	}
	profileUnlock := chromebookmarks.LockProfile(pdir)
	defer profileUnlock()
	loaded, lerr := chromebookmarks.Load(pdir)
	if lerr != nil {
		return res, fmt.Errorf("该实例暂无可导入的书签文件或文件不可读")
	}

	var roots []map[string]any
	if bar := loaded.Root("bookmark_bar"); bar != nil {
		roots = append(roots, bar)
	}
	if other := loaded.Root("other"); other != nil {
		roots = append(roots, other)
	}
	if synced := loaded.Root("synced"); synced != nil {
		roots = append(roots, synced)
	}
	if len(roots) == 0 {
		return res, nil
	}

	err = s.withLibraryTx(func(c context.Context, tx *store.Store, byID map[string]model.BookmarkNode, children map[string][]model.BookmarkNode) error {
		var importChildren func(parentID *string, items []map[string]any) error
		importChildren = func(parentID *string, items []map[string]any) error {
			key := parentKey(parentID)
			siblings := children[key]
			existingFolders := make(map[string]string)
			existingURLs := make(map[string]struct{})
			for _, sib := range siblings {
				if sib.Kind == model.BookmarkKindFolder {
					if _, ok := existingFolders[sib.Name]; !ok {
						existingFolders[sib.Name] = sib.ID
					}
				} else if sib.Kind == model.BookmarkKindBookmark {
					existingURLs[sib.URL] = struct{}{}
				}
			}
			for _, item := range items {
				switch chromebookmarks.TypeOf(item) {
				case "folder":
					name := strings.TrimSpace(chromebookmarks.NameOf(item))
					if name == "" {
						if err := importChildren(parentID, chromebookmarks.Children(item)); err != nil {
							return err
						}
						// Refresh outer dedup maps with any nodes inserted while flattening
						// the unnamed folder so later siblings never create duplicates.
						for _, sib := range children[key] {
							if sib.Kind == model.BookmarkKindFolder {
								if _, ok := existingFolders[sib.Name]; !ok {
									existingFolders[sib.Name] = sib.ID
								}
							} else if sib.Kind == model.BookmarkKindBookmark {
								existingURLs[sib.URL] = struct{}{}
							}
						}
						continue
					}
					folderID, exists := existingFolders[name]
					if !exists {
						created, cerr := tx.CreateBookmarkNode(c, model.BookmarkNode{
							Kind:      model.BookmarkKindFolder,
							Name:      name,
							ParentID:  parentID,
							SortOrder: nextSortOrder(children[key]),
						})
						if cerr != nil {
							return cerr
						}
						folderID = created.ID
						existingFolders[name] = folderID
						byID[folderID] = created
						children[key] = append(children[key], created)
						res.AddedFolders++
					}
					fid := folderID
					if err := importChildren(&fid, chromebookmarks.Children(item)); err != nil {
						return err
					}
				case "url":
					rawURL := strings.TrimSpace(chromebookmarks.URLOf(item))
					if err := validateLibraryURL(rawURL); err != nil {
						res.SkippedBookmarks++
						continue
					}
					if _, dup := existingURLs[rawURL]; dup {
						res.SkippedBookmarks++
						continue
					}
					name := strings.TrimSpace(chromebookmarks.NameOf(item))
					if name == "" {
						name = rawURL
					}
					created, cerr := tx.CreateBookmarkNode(c, model.BookmarkNode{
						Kind:      model.BookmarkKindBookmark,
						Name:      name,
						URL:       rawURL,
						ParentID:  parentID,
						SortOrder: nextSortOrder(children[key]),
					})
					if cerr != nil {
						return cerr
					}
					existingURLs[rawURL] = struct{}{}
					byID[created.ID] = created
					children[key] = append(children[key], created)
					res.AddedBookmarks++
				}
			}
			return nil
		}
		for _, root := range roots {
			if err := importChildren(nil, chromebookmarks.Children(root)); err != nil {
				return err
			}
		}
		return nil
	})
	return res, err
}

// shutdown releases cached SQLite prepared statements held by BookmarkService.
func (s *BookmarkService) shutdown() error {
	if s.ownsStore && s.store != nil {
		return s.store.Close()
	}
	return nil
}
