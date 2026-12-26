package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/store"
)

// requireInstanceAtRest gates destructive and rebinding operations: refuses
// running, transient, and StatusUnknown instances, and checks profileLocked to
// catch untracked browsers (e.g. self-restarted after an update).
func (s *InstanceService) requireInstanceAtRest(inst model.Instance, action string) error {
	switch s.effectiveStatus(inst) {
	case model.StatusStopped, model.StatusError:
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

func (s *InstanceService) deleteInstanceRow(c context.Context, id string, delFn func(context.Context, string) error) error {
	if err := delFn(c, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("实例不存在")
		}
		return err
	}
	if s.onInstanceDeleted != nil {
		s.onInstanceDeleted(c, id)
	}
	return nil
}

// DeleteInstance removes ONLY the instance's metadata record (profile files on
// disk are kept untouched). Refuses if the instance is not verifiably at rest.
func (s *InstanceService) DeleteInstance(operationID string, id string) error {
	op := beginOp(s.Auditor, operationID, "浏览器实例", "instance.delete", "instance", id)
	err := s.deleteInstance(id)
	finishOp(op, err)
	if err == nil {
		s.notifyStateChange()
	}
	return err
}

func (s *InstanceService) deleteInstance(id string) error {
	c, cancel := ctx()
	defer cancel()
	unlock := s.lockInstanceFiles(id)
	defer unlock()
	inst, err := s.loadInstance(c, id)
	if err != nil {
		return err
	}
	if err := s.requireInstanceAtRest(inst, "删除"); err != nil {
		return err
	}
	if err := s.deleteInstanceRow(c, id, s.store.DeleteInstance); err != nil {
		return err
	}
	s.log.Info("instance metadata deleted (profile files kept)", "id", id)
	return nil
}

// DeleteInstanceAndProfile safely removes both the instance record and its
// profile directory: verifies containment, moves the directory to a quarantine
// slot, deletes the DB row (rolling back the quarantine rename on DB failure),
// and wipes the quarantine directory only after the DB row is gone.
func (s *InstanceService) DeleteInstanceAndProfile(operationID string, id string) error {
	op := beginOp(s.Auditor, operationID, "浏览器实例", "instance.delete_with_profile", "instance", id)
	err := s.deleteInstanceAndProfile(id, op)
	finishOp(op, err)
	return err
}

func (s *InstanceService) deleteInstanceAndProfile(id string, op *logging.Operation) error {
	c, cancel := ctx()
	defer cancel()
	deleted := false
	defer func() {
		if deleted {
			s.notifyStateChange()
		}
	}()
	unlock := s.lockInstanceFiles(id)
	defer unlock()
	in, err := s.loadInstance(c, id)
	if err != nil {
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
		if err := s.deleteInstanceRow(c, id, s.store.DeleteInstance); err != nil {
			return err
		}
		deleted = true
		op.Step("删除数据库记录", logging.StatusSuccess, nil)
		s.log.Info("instance deleted (no profile directory on disk)", "id", id)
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
	deleted = true
	op.Step("删除数据库记录", logging.StatusSuccess, nil)
	if s.onInstanceDeleted != nil {
		s.onInstanceDeleted(c, id)
	}

	if err := removeAllWritable(quarantinePath); err != nil {
		op.Step("清理 Profile 数据", logging.StatusFailed, nil)
		return fmt.Errorf("实例记录已删除，但 Profile 数据清理不完全（残留在隔离目录 %s）：%w", quarantinePath, err)
	}
	op.Step("清理 Profile 数据", logging.StatusSuccess, nil)
	s.log.Info("instance and profile deleted", "id", id, "dir", in.UserDataDir)
	return nil
}

// removeAllWritable retries removal after clearing read-only bits on managed
// profile directories and regular files without following symlinks.
func removeAllWritable(root string) error {
	if err := os.RemoveAll(root); err == nil {
		return nil
	}
	makeTreeWritable(root)
	return os.RemoveAll(root)
}

func makeTreeWritable(p string) {
	info, err := os.Lstat(p)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		return
	}
	if !info.IsDir() {
		_ = os.Chmod(p, 0o600)
		return
	}
	_ = os.Chmod(p, 0o700)
	entries, err := os.ReadDir(p)
	if err != nil {
		return
	}
	for _, e := range entries {
		makeTreeWritable(filepath.Join(p, e.Name()))
	}
}

// verifiedProfileTarget proves stored is strictly inside data/profiles, is not
// a symlink or Windows reparse point (isReparsePoint is fail-closed), and
// resolves via resolveFinalPath strictly inside the resolved profiles root.
func isStrictlyWithinDir(target, root string) bool {
	t, r := filepath.Clean(target), filepath.Clean(root)
	if runtime.GOOS == "windows" {
		t, r = strings.ToLower(t), strings.ToLower(r)
	}
	if t == r {
		return false
	}
	sep := string(os.PathSeparator)
	if !strings.HasSuffix(r, sep) {
		r += sep
	}
	return strings.HasPrefix(t, r)
}

func (s *InstanceService) verifiedProfileTarget(stored string) (string, error) {
	cleanTarget := filepath.Clean(filepath.Join(s.layout.Data, filepath.FromSlash(stored)))
	cleanProfiles := filepath.Clean(s.layout.Profiles)
	if !isStrictlyWithinDir(cleanTarget, cleanProfiles) {
		return "", fmt.Errorf("拒绝删除：目标路径不在 profiles 目录之内")
	}
	info, err := os.Lstat(cleanTarget)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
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
	if !isStrictlyWithinDir(resolvedTarget, resolvedProfiles) {
		return "", fmt.Errorf("拒绝删除：目标真实路径不在 profiles 目录之内")
	}
	return resolvedTarget, nil
}
