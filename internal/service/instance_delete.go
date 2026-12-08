package service

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/store"
)

// requireInstanceAtRest gates destructive or rebinding operations:
// the instance must be verifiably at rest. A running (or starting/
// stopping) instance refuses outright; an instance whose runtime
// state cannot be confirmed also refuses — acting on an
// unconfirmed browser could endanger its data.
func (s *InstanceService) requireInstanceAtRest(inst model.Instance, action string) error {
	switch s.effectiveStatus(inst) {
	case model.StatusStopped, model.StatusError:
		// A browser that restarted itself (update or crash
		// recovery) is no longer the tracked process, so the
		// status says stopped while a live browser still owns
		// the profile. Refuse when its lockfile is held.
		if folder := profileFolder(inst.UserDataDir); folder != "" &&
			profileLocked(filepath.Join(s.layout.Profiles, folder)) {
			return fmt.Errorf("实例文件正被浏览器占用（可能是浏览器自行重启），请先关闭该实例的浏览器")
		}
		return nil
	case model.StatusUnknown:
		return fmt.Errorf("实例运行状态无法确认，不能%s", action)
	default:
		return fmt.Errorf("实例正在运行，不能%s", action)
	}
}

// DeleteInstance removes ONLY the instance's metadata (and, via the
// schema cascade, its bookmarks). The profile directory on disk is
// deliberately left untouched: browser data is never deleted as a
// side effect of removing a record.
// DeleteInstance deletes instance metadata only (recorded,
// unified recording).
func (s *InstanceService) DeleteInstance(operationID string, id string) error {
	op := beginOp(s.Auditor, operationID, "浏览器实例", "instance.delete", "instance", id)
	err := s.deleteInstance(id)
	finishOp(op, err)
	return err
}

func (s *InstanceService) deleteInstance(id string) error {
	unlock := s.lockInstanceFiles(id)
	defer unlock()
	c, cancel := ctx()
	defer cancel()
	inst, err := s.store.GetInstance(c, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("实例不存在")
		}
		return err
	}
	if err := s.requireInstanceAtRest(inst, "删除"); err != nil {
		return err
	}
	if err := s.store.DeleteInstance(c, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("实例不存在")
		}
		return err
	}
	s.log.Info("instance metadata deleted (profile files kept)", "id", id)
	if s.OnInstanceDeleted != nil {
		s.OnInstanceDeleted(id)
	}
	s.notifyChanged()
	return nil
}

// DeleteInstanceAndProfile removes the profile directory AND the
// metadata. It is structured so no failure loses data silently:
//
//  1. verifiedProfileTarget proves the directory is not a link /
//     reparse point and its resolved real path lies strictly inside
//     the profiles directory.
//  2. os.Rename moves the verified directory into a quarantine slot
//     under profiles.
//  3. The database record is deleted. If that fails, the directory
//     is renamed back so profile and record both stay intact.
//  4. Only with the record gone is the quarantine directory removed.
//     A wipe failure leaves the data in the quarantine slot and
//     reports its path in the error.
//
// An instance that is running (or whose runtime state cannot be
// confirmed) is refused before any of this.
func (s *InstanceService) DeleteInstanceAndProfile(operationID string, id string) error {
	op := beginOp(s.Auditor, operationID, "浏览器实例", "instance.delete_with_profile", "instance", id)
	err := s.deleteInstanceAndProfile(id, op)
	finishOp(op, err)
	return err
}

func (s *InstanceService) deleteInstanceAndProfile(id string, op *logging.Operation) error {
	c, cancel := ctx()
	defer cancel()
	// Hold the instance's file lock for the whole destruction: a
	// bookmark write must never run against a folder being deleted.
	unlock := s.lockInstanceFiles(id)
	defer unlock()
	in, err := s.store.GetInstance(c, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("实例不存在")
		}
		return err
	}
	if err := s.requireInstanceAtRest(in, "删除"); err != nil {
		return err
	}
	target, err := s.verifiedProfileTarget(in.UserDataDir)
	if err != nil {
		op.Step("校验 Profile 路径", logging.StatusFailed, nil)
		return err
	}
	op.Step("校验 Profile 路径", logging.StatusSuccess, nil)
	if target == "" {
		// Nothing on disk: only the record needs to go.
		if err := s.store.DeleteInstance(c, id); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("实例不存在")
			}
			return err
		}
		op.Step("删除数据库记录", logging.StatusSuccess, nil)
		s.log.Info("instance deleted (no profile directory on disk)", "id", id)
		s.notifyChanged()
		return nil
	}

	qid, err := store.NewID()
	if err != nil {
		op.Step("移动 Profile 到隔离区", logging.StatusFailed, nil)
		return err
	}
	quarantinePath := filepath.Join(s.layout.Profiles, ".debrowser-quarantine-"+qid)
	if err := os.Rename(target, quarantinePath); err != nil {
		op.Step("移动 Profile 到隔离区", logging.StatusFailed, nil)
		return fmt.Errorf("隔离 Profile 目录失败：%w", err)
	}
	op.Step("移动 Profile 到隔离区", logging.StatusSuccess, nil)

	if err := s.deleteRecord(c, id); err != nil {
		op.Step("删除数据库记录", logging.StatusFailed, nil)
		if rerr := os.Rename(quarantinePath, target); rerr != nil {
			return fmt.Errorf("删除实例记录失败，且 Profile 目录恢复失败（数据保留在隔离目录 %s）：%w", quarantinePath, err)
		}
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("实例不存在")
		}
		return err
	}
	op.Step("删除数据库记录", logging.StatusSuccess, nil)

	s.scheduleQuarantineCleanup(quarantinePath)
	op.Step("异步清理 Profile 数据", logging.StatusSuccess, nil)
	s.log.Info("instance and profile deleted (quarantined for async cleanup)", "id", id, "dir", in.UserDataDir)
	if s.OnInstanceDeleted != nil {
		s.OnInstanceDeleted(id)
	}
	s.notifyChanged()
	return nil
}

// removeAllWritable removes root and its contents, clearing read-only
// attributes (common on Chromium profile files on Windows) if the
// initial os.RemoveAll fails.
func removeAllWritable(root string) error {
	if err := os.RemoveAll(root); err == nil {
		return nil
	}
	_ = filepath.WalkDir(root, func(p string, _ fs.DirEntry, err error) error {
		if err == nil {
			_ = os.Chmod(p, 0o600)
		}
		return nil
	})
	return os.RemoveAll(root)
}

// verifiedProfileTarget proves that the stored profile path is safe
// to delete and returns the RESOLVED absolute path to remove (""
// when nothing exists on disk). String containment is only the first
// gate; the real proof is filesystem-based:
//
//  1. The lexical target must be strictly inside the profiles dir.
//  2. The target itself must not be a symbolic link / reparse point
//     (deleting "through" it is refused outright, wherever it aims).
//  3. resolveFinalPath resolves EVERY component — intermediate
//     symlinks and Windows junctions/reparse points included
//     (EvalSymlinks on Unix, GetFinalPathNameByHandle on Windows,
//     where EvalSymlinks alone misses a junction that is the final
//     component) — and the resolved target must still be strictly
//     inside the resolved profiles directory. Anything that cannot
//     be proven inside is refused.
//
// Deleting the resolved path (rather than the lexical one) keeps the
// verified location and the deleted location identical.
func (s *InstanceService) verifiedProfileTarget(stored string) (string, error) {
	target := filepath.Join(s.layout.Data, filepath.FromSlash(stored))
	cleanTarget := filepath.Clean(target)
	cleanProfiles := filepath.Clean(s.layout.Profiles)
	if !isStrictSubpath(cleanTarget, cleanProfiles) {
		return "", fmt.Errorf("拒绝删除：目标路径不在 profiles 目录之内")
	}
	info, err := os.Lstat(cleanTarget)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil // nothing on disk: nothing to protect
		}
		return "", fmt.Errorf("拒绝删除：无法检查目标路径：%w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || isReparsePoint(cleanTarget) {
		return "", fmt.Errorf("拒绝删除：Profile 目录本身是符号链接")
	}
	resolvedProfiles, err := resolveFinalPath(cleanProfiles)
	if err != nil {
		return "", fmt.Errorf("拒绝删除：无法解析 profiles 目录：%w", err)
	}
	resolvedTarget, err := resolveFinalPath(cleanTarget)
	if err != nil {
		return "", fmt.Errorf("拒绝删除：无法解析目标真实路径：%w", err)
	}
	if !isStrictSubpath(resolvedTarget, resolvedProfiles) {
		return "", fmt.Errorf("拒绝删除：目标真实路径不在 profiles 目录之内")
	}
	return resolvedTarget, nil
}

// isStrictSubpath reports whether target is strictly inside root using
// case-insensitive prefix comparison to match Windows NTFS path semantics.
func isStrictSubpath(target, root string) bool {
	if strings.EqualFold(target, root) {
		return false
	}
	prefix := root + string(os.PathSeparator)
	return len(target) > len(prefix) && strings.EqualFold(target[:len(prefix)], prefix)
}

const quarantinePrefix = ".debrowser-quarantine-"

func (s *InstanceService) scheduleQuarantineCleanup(path string) {
	s.deleteWG.Add(1)
	go func() {
		defer s.deleteWG.Done()
		if err := removeAllWritable(path); err != nil && s.log != nil {
			s.log.Warn("async quarantine cleanup incomplete", "path", path, "error", err)
		}
	}()
}

// sweepOrphanQuarantines removes leftover quarantine directories left behind
// by a previous crash or forced exit, running asynchronously under deleteWG.
func (s *InstanceService) sweepOrphanQuarantines() {
	if s.layout.Profiles == "" {
		return
	}
	entries, err := os.ReadDir(s.layout.Profiles)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), quarantinePrefix) {
			s.scheduleQuarantineCleanup(filepath.Join(s.layout.Profiles, e.Name()))
		}
	}
}
