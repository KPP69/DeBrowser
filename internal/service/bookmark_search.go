package service

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/KPP69/DeBrowser/internal/chromebookmarks"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/store"
)

func bookmarkGroupKey(name, rawURL string) string {
	b, _ := json.Marshal([]string{"b", name, rawURL})
	return string(b)
}

func folderGroupKey(rootKey string, path []string, name string) string {
	parts := make([]string, 0, 3+len(path))
	parts = append(parts, "f", rootKey)
	parts = append(parts, path...)
	parts = append(parts, name)
	b, _ := json.Marshal(parts)
	return string(b)
}

type bookmarkTarget struct {
	InstanceID string
	RootKey    string
	NodeID     string
	ParentID   string
	Path       []string
	Name       string
	URL        string
}

type bookmarkGroup struct {
	Key     string
	Name    string
	URL     string
	Targets []bookmarkTarget
}

type bookmarkSearchSession struct {
	Kind      string
	Groups    []bookmarkGroup
	CreatedAt time.Time
}

// BookmarkSearchGroup is one content-aggregated match group returned to the UI.
// Instance identities are omitted; exact targets stay in the server-side session.
type BookmarkSearchGroup struct {
	Key           string `json:"key"`
	Name          string `json:"name"`
	URL           string `json:"url"`
	InstanceCount int    `json:"instanceCount"`
}

// BookmarkSearchResult returns aggregated search groups and a short-lived
// session token for subsequent ApplySearchEdit / ApplySearchDelete calls.
type BookmarkSearchResult struct {
	Token              string                `json:"token"`
	Kind               string                `json:"kind"`
	Groups             []BookmarkSearchGroup `json:"groups"`
	UncheckedInstances int                   `json:"uncheckedInstances"`
}

const (
	searchSessionTTL = 30 * time.Minute
	maxSearchSession = 8
)

// SearchInstanceBookmarks searches bookmarks or folders across all readable,
// confirmed-stopped instances and stores exact per-instance targets in a
// short-lived session referenced by the returned token.
func (s *BookmarkService) SearchInstanceBookmarks(operationID string, query string, kind string) (BookmarkSearchResult, error) {
	op := beginOp(s.Auditor, operationID, "书签管理", "bookmark.search", "browser_instance", "")
	result, err := s.searchInstanceBookmarks(query, kind)
	finishOp(op, err)
	return result, err
}

func (s *BookmarkService) searchInstanceBookmarks(query string, kind string) (BookmarkSearchResult, error) {
	result := BookmarkSearchResult{Kind: kind, Groups: []BookmarkSearchGroup{}}
	if kind != model.BookmarkKindBookmark && kind != model.BookmarkKindFolder {
		return result, fmt.Errorf("搜索类型无效")
	}
	q := strings.ToLower(strings.TrimSpace(query))
	c, cancel := ctx()
	defer cancel()
	instances, err := s.store.ListInstances(c)
	if err != nil {
		return result, err
	}
	groups := map[string]*bookmarkGroup{}
	var order []string
	addTarget := func(key string, t bookmarkTarget) {
		g, ok := groups[key]
		if !ok {
			g = &bookmarkGroup{Key: key, Name: t.Name, URL: t.URL}
			groups[key] = g
			order = append(order, key)
		}
		g.Targets = append(g.Targets, t)
	}
	for _, inst := range instances {
		instUnlock, _, dir, gate, gerr := s.instances.lockBookmarkAccess(inst.ID)
		if gerr != nil || gate != BookmarkGateStopped {
			if instUnlock != nil {
				instUnlock()
			}
			result.UncheckedInstances++
			continue
		}
		pdir, rerr := bookmarkProfileDir(dir)
		if rerr != nil {
			if instUnlock != nil {
				instUnlock()
			}
			result.UncheckedInstances++
			continue
		}
		unlock := chromebookmarks.LockProfile(pdir)
		loaded, lerr := chromebookmarks.LoadOrEmpty(pdir)
		unlock()
		if instUnlock != nil {
			instUnlock()
		}
		if lerr != nil {
			result.UncheckedInstances++
			continue
		}
		if kind == model.BookmarkKindBookmark {
			loaded.WalkBookmarks(func(b chromebookmarks.FlatBookmark) {
				if q != "" && !strings.Contains(strings.ToLower(b.Name), q) && !strings.Contains(strings.ToLower(b.URL), q) {
					return
				}
				addTarget(bookmarkGroupKey(b.Name, b.URL), bookmarkTarget{
					InstanceID: inst.ID, RootKey: b.RootKey, NodeID: b.NodeID,
					ParentID: b.ParentID, Path: b.Path, Name: b.Name, URL: b.URL,
				})
			})
		} else {
			loaded.WalkFolders(func(fl chromebookmarks.FlatFolder) {
				if q != "" && !strings.Contains(strings.ToLower(fl.Name), q) {
					return
				}
				key := folderGroupKey(fl.RootKey, fl.Path, fl.Name)
				addTarget(key, bookmarkTarget{
					InstanceID: inst.ID, RootKey: fl.RootKey, NodeID: fl.NodeID,
					ParentID: fl.ParentID, Path: fl.Path, Name: fl.Name,
				})
			})
		}
	}
	session := &bookmarkSearchSession{Kind: kind, CreatedAt: time.Now()}
	for _, key := range order {
		session.Groups = append(session.Groups, *groups[key])
	}
	token, err := store.NewID()
	if err != nil {
		return result, err
	}
	s.rememberSession(token, session)
	result.Token = token
	for _, g := range session.Groups {
		result.Groups = append(result.Groups, BookmarkSearchGroup{
			Key: g.Key, Name: g.Name, URL: g.URL,
			InstanceCount: countTargetInstances(g.Targets),
		})
	}
	return result, nil
}

func countTargetInstances(targets []bookmarkTarget) int {
	seen := map[string]struct{}{}
	for _, t := range targets {
		seen[t.InstanceID] = struct{}{}
	}
	return len(seen)
}

func isSessionExpired(session *bookmarkSearchSession, now time.Time) bool {
	return now.Sub(session.CreatedAt) >= searchSessionTTL
}

func (s *BookmarkService) removeSessionLocked(token string) {
	delete(s.sessions, token)
	kept := s.sessOrder[:0]
	for _, t := range s.sessOrder {
		if t != token {
			kept = append(kept, t)
		}
	}
	s.sessOrder = kept
}

func (s *BookmarkService) rememberSession(token string, session *bookmarkSearchSession) {
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	now := time.Now()
	kept := s.sessOrder[:0]
	for _, t := range s.sessOrder {
		if t == token {
			continue
		}
		if old, ok := s.sessions[t]; ok && !isSessionExpired(old, now) {
			kept = append(kept, t)
		} else {
			delete(s.sessions, t)
		}
	}
	s.sessOrder = append(kept, token)
	s.sessions[token] = session
	for len(s.sessOrder) > maxSearchSession {
		delete(s.sessions, s.sessOrder[0])
		s.sessOrder = s.sessOrder[1:]
	}
}

func (s *BookmarkService) lookupSession(token string) (*bookmarkSearchSession, error) {
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	session, ok := s.sessions[token]
	if !ok {
		return nil, fmt.Errorf("搜索结果已过期，请重新搜索")
	}
	if isSessionExpired(session, time.Now()) {
		s.removeSessionLocked(token)
		return nil, fmt.Errorf("搜索结果已过期，请重新搜索")
	}
	return session, nil
}

func (s *BookmarkService) consumeSession(token string) (*bookmarkSearchSession, error) {
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	session, ok := s.sessions[token]
	if !ok {
		s.removeSessionLocked(token)
		return nil, fmt.Errorf("搜索结果已过期，请重新搜索")
	}
	s.removeSessionLocked(token)
	if isSessionExpired(session, time.Now()) {
		return nil, fmt.Errorf("搜索结果已过期，请重新搜索")
	}
	return session, nil
}

// ApplySearchResult aggregates the outcome of a batch search edit or delete
// without exposing individual instance identities.
type ApplySearchResult struct {
	UpdatedInstances int `json:"updatedInstances"`
	FailedInstances  int `json:"failedInstances"`
	SkippedInstances int `json:"skippedInstances"`
	AffectedNodes    int `json:"affectedNodes"`
	FailedNodes      int `json:"failedNodes"`
}

// ApplySearchEdit renames or retargets the selected search groups across their
// matching stopped instances. Only profile Bookmarks files are modified.
func (s *BookmarkService) ApplySearchEdit(operationID string, token string, groupKeys []string, newName string, newURL string) (ApplySearchResult, error) {
	op := beginOp(s.Auditor, operationID, "书签管理", "bookmark.search_edit", "browser_instance", "")
	trimmedName := strings.TrimSpace(newName)
	trimmedURL := strings.TrimSpace(newURL)
	if trimmedName == "" && trimmedURL == "" {
		err := fmt.Errorf("请填写新的名称或网址")
		finishOp(op, err)
		return ApplySearchResult{}, err
	}
	if trimmedURL != "" {
		if err := validateLibraryURL(trimmedURL); err != nil {
			finishOp(op, err)
			return ApplySearchResult{}, err
		}
	}
	if session, serr := s.lookupSession(token); serr == nil && session.Kind == model.BookmarkKindFolder && trimmedName == "" {
		err := fmt.Errorf("文件夹名称不能为空")
		finishOp(op, err)
		return ApplySearchResult{}, err
	}
	result, err := s.applySearch(token, groupKeys, func(node map[string]any, kind string) (bool, error) {
		changed := false
		if kind == model.BookmarkKindBookmark {
			if trimmedName != "" && chromebookmarks.NameOf(node) != trimmedName {
				chromebookmarks.SetName(node, trimmedName)
				changed = true
			}
			if trimmedURL != "" && chromebookmarks.URLOf(node) != trimmedURL {
				chromebookmarks.SetURL(node, trimmedURL)
				changed = true
			}
			return changed, nil
		}
		if trimmedName == "" {
			return false, fmt.Errorf("文件夹名称不能为空")
		}
		if chromebookmarks.NameOf(node) != trimmedName {
			chromebookmarks.SetName(node, trimmedName)
			changed = true
		}
		return changed, nil
	})
	finishOp(op, err)
	return result, err
}

// ApplySearchDelete removes the selected search groups (and folder subtrees)
// from their matching stopped instances. Only profile Bookmarks files change.
func (s *BookmarkService) ApplySearchDelete(operationID string, token string, groupKeys []string) (ApplySearchResult, error) {
	op := beginOp(s.Auditor, operationID, "书签管理", "bookmark.search_delete", "browser_instance", "")
	result, err := s.applySearch(token, groupKeys, nil)
	finishOp(op, err)
	return result, err
}

func (s *BookmarkService) applySearch(token string, groupKeys []string, mutate func(node map[string]any, kind string) (bool, error)) (ApplySearchResult, error) {
	result := ApplySearchResult{}
	session, err := s.lookupSession(token)
	if err != nil {
		return result, err
	}
	if len(groupKeys) == 0 {
		return result, fmt.Errorf("没有选择搜索结果")
	}
	wanted := make(map[string]bool, len(groupKeys))
	for _, k := range groupKeys {
		wanted[k] = true
	}
	perInstance := map[string][]bookmarkTarget{}
	var instanceOrder []string
	for _, g := range session.Groups {
		if !wanted[g.Key] {
			continue
		}
		for _, t := range g.Targets {
			if _, ok := perInstance[t.InstanceID]; !ok {
				instanceOrder = append(instanceOrder, t.InstanceID)
			}
			perInstance[t.InstanceID] = append(perInstance[t.InstanceID], t)
		}
	}
	if len(instanceOrder) == 0 {
		return result, fmt.Errorf("所选搜索结果没有可操作的目标")
	}
	if _, err := s.consumeSession(token); err != nil {
		return result, err
	}
	sort.Strings(instanceOrder)
	for _, instanceID := range instanceOrder {
		s.applyToInstance(instanceID, perInstance[instanceID], session.Kind, mutate, &result)
	}
	return result, nil
}

func (s *BookmarkService) applyToInstance(instanceID string, targets []bookmarkTarget, kind string, mutate func(node map[string]any, kind string) (bool, error), result *ApplySearchResult) {
	// Re-acquire the stop-gate lock before mutating: if the instance started
	// since the search, skip it rather than racing with a running browser.
	unlock, _, dir, gate, err := s.instances.lockBookmarkAccess(instanceID)
	if unlock != nil {
		defer unlock()
	}
	if err != nil {
		result.FailedInstances++
		result.FailedNodes += len(targets)
		return
	}
	if gate != BookmarkGateStopped {
		result.SkippedInstances++
		return
	}
	pdir, rerr := bookmarkProfileDir(dir)
	if rerr != nil {
		result.FailedInstances++
		result.FailedNodes += len(targets)
		return
	}
	profileUnlock := chromebookmarks.LockProfile(pdir)
	defer profileUnlock()
	loaded, err := chromebookmarks.LoadOrEmpty(pdir)
	if err != nil {
		result.FailedInstances++
		result.FailedNodes += len(targets)
		return
	}

	// Phase 1: build an O(N) node index once and verify EVERY target against
	// the freshly loaded file before mutating anything. Per-instance writes are
	// strictly all-or-nothing so disk is never partially mutated on failure.
	type verifiedTarget struct {
		node   map[string]any
		parent map[string]any
		depth  int
	}
	wantType := "url"
	if kind == model.BookmarkKindFolder {
		wantType = "folder"
	}
	nodeIdx := loaded.BuildIndex()
	verified := make([]verifiedTarget, 0, len(targets))
	seenNodeIDs := make(map[string]struct{}, len(targets))
	for _, t := range targets {
		if _, dup := seenNodeIDs[t.NodeID]; dup {
			continue
		}
		seenNodeIDs[t.NodeID] = struct{}{}
		entry, ok := nodeIdx[t.NodeID]
		if !ok || entry.RootKey != t.RootKey || !slices.Equal(entry.Path, t.Path) ||
			chromebookmarks.NameOf(entry.Node) != t.Name ||
			chromebookmarks.TypeOf(entry.Node) != wantType ||
			(kind == model.BookmarkKindBookmark && chromebookmarks.URLOf(entry.Node) != t.URL) ||
			(mutate == nil && entry.Parent == nil) {
			result.FailedInstances++
			result.FailedNodes += len(targets)
			return
		}
		verified = append(verified, verifiedTarget{node: entry.Node, parent: entry.Parent, depth: len(t.Path)})
	}

	// Phase 2: apply in-place edits, or delete deepest-first so a selected
	// subfolder is removed and counted before its selected parent deletes the
	// remainder of the subtree. Any mutation error aborts before Save.
	applied := 0
	if mutate != nil {
		for _, v := range verified {
			changed, err := mutate(v.node, kind)
			if err != nil {
				result.FailedInstances++
				result.FailedNodes += len(targets)
				return
			}
			if changed {
				applied++
			}
		}
	} else {
		sort.SliceStable(verified, func(i, j int) bool { return verified[i].depth > verified[j].depth })
		for _, v := range verified {
			count := subtreeNodeCount(v.node)
			if v.parent == nil || !chromebookmarks.RemoveFromParent(v.parent, v.node) {
				result.FailedInstances++
				result.FailedNodes += len(targets)
				return
			}
			applied += count
		}
	}
	if applied > 0 {
		if err := chromebookmarks.Save(pdir, loaded); err != nil {
			result.FailedInstances++
			result.FailedNodes += applied
			return
		}
		result.AffectedNodes += applied
	}
	result.UpdatedInstances++
}

func subtreeNodeCount(node map[string]any) int {
	count := 1
	for _, child := range chromebookmarks.Children(node) {
		count += subtreeNodeCount(child)
	}
	return count
}
