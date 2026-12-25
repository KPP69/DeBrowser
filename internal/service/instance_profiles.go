package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/winfs"
)

func (s *InstanceService) validateProfileName(name string) error {
	if name == "" {
		return fmt.Errorf("实例文件名称不能为空")
	}
	if strings.ContainsAny(name, "/\\") {
		return fmt.Errorf("实例文件名称不能包含路径分隔符")
	}
	if strings.HasPrefix(name, ".") {
		return fmt.Errorf("实例文件名称不能以点开头")
	}
	return validateProfileComponent(name)
}

func profileFolder(stored string) string {
	rest, ok := strings.CutPrefix(filepath.ToSlash(stored), "profiles/")
	if !ok || rest == "" || strings.Contains(rest, "/") {
		return ""
	}
	return rest
}

func foldName(name string) string { return strings.ToLower(name) }

func (s *InstanceService) boundProfileFolders(c context.Context) (map[string]bool, error) {
	dirs, err := s.store.ListInstanceUserDataDirs(c)
	if err != nil {
		return nil, err
	}
	bound := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		if f := profileFolder(d); f != "" {
			bound[foldName(f)] = true
		}
	}
	return bound, nil
}

func (s *InstanceService) diskProfileFolders() (map[string]string, error) {
	entries, err := os.ReadDir(s.layout.Profiles)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]string{}, nil
		}
		return nil, fmt.Errorf("读取实例文件目录失败：%w", err)
	}
	out := make(map[string]string, len(entries))
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if reparse, rerr := winfs.IsReparsePoint(filepath.Join(s.layout.Profiles, name)); rerr != nil || reparse {
			continue
		}
		out[foldName(name)] = name
	}
	return out, nil
}

func (s *InstanceService) profileFolderTaken(c context.Context, name, exceptFold string) (bool, error) {
	folded := foldName(name)
	if folded == exceptFold {
		return false, nil
	}
	bound, err := s.boundProfileFolders(c)
	if err != nil || bound[folded] {
		return bound[folded], err
	}
	disk, err := s.diskProfileFolders()
	if err != nil {
		return false, err
	}
	_, ok := disk[folded]
	return ok, nil
}

func (s *InstanceService) createProfileDir(c context.Context, name string) (string, error) {
	taken, err := s.profileFolderTaken(c, name, "")
	if err != nil {
		return "", err
	}
	if taken {
		return "", fmt.Errorf("实例文件名称 %q 已存在，请使用其他名称", name)
	}
	if err := os.MkdirAll(s.layout.Profiles, 0o755); err != nil {
		return "", fmt.Errorf("创建实例文件目录失败：%w", err)
	}
	abs := filepath.Join(s.layout.Profiles, name)
	if err := os.Mkdir(abs, 0o755); err != nil {
		if os.IsExist(err) {
			return "", fmt.Errorf("实例文件名称 %q 已存在，请使用其他名称", name)
		}
		return "", fmt.Errorf("创建实例文件目录失败：%w", err)
	}
	return abs, nil
}

func (s *InstanceService) allocateDefaultProfile(c context.Context) (string, string, error) {
	for attempt := 0; attempt < 10000; attempt++ {
		seq, err := s.store.NextProfileSeq(c)
		if err != nil {
			return "", "", err
		}
		name := fmt.Sprintf("P-%d", seq)
		taken, err := s.profileFolderTaken(c, name, "")
		if err != nil {
			return "", "", err
		}
		if taken {
			continue
		}
		abs, err := s.createProfileDir(c, name)
		if err != nil {
			return "", "", err
		}
		return name, abs, nil
	}
	return "", "", fmt.Errorf("无法分配默认实例文件编号")
}

// availableProfiles returns profile folders on disk that are unbound in DB,
// have no active runtime record, pass name validation, and are not locked by
// an untracked/self-restarted browser.
func (s *InstanceService) availableProfiles(c context.Context) ([]model.ProfileDirInfo, error) {
	bound, err := s.boundProfileFolders(c)
	if err != nil {
		return nil, err
	}
	runtimes, err := s.store.ListInstanceRuntimes(c)
	if err != nil {
		return nil, err
	}
	for _, rt := range runtimes {
		if f := profileFolder(rt.UserDataDir); f != "" {
			bound[foldName(f)] = true
		}
	}
	disk, err := s.diskProfileFolders()
	if err != nil {
		return nil, err
	}
	out := []model.ProfileDirInfo{}
	for folded, name := range disk {
		if bound[folded] || s.validateProfileName(name) != nil {
			continue
		}
		absPath := filepath.Join(s.layout.Profiles, name)
		if winfs.ProfileLocked(absPath) {
			continue
		}
		out = append(out, model.ProfileDirInfo{Name: name, Path: absPath})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ListAvailableProfiles returns existing unbound, unlocked profile directories
// under data/profiles that are safe to attach to an instance.
func (s *InstanceService) ListAvailableProfiles() ([]model.ProfileDirInfo, error) {
	c, cancel := ctx()
	defer cancel()
	return s.availableProfiles(c)
}

func (s *InstanceService) requireAvailableProfile(c context.Context, name string) (string, error) {
	if err := s.validateProfileName(name); err != nil {
		return "", err
	}
	avail, err := s.availableProfiles(c)
	if err != nil {
		return "", err
	}
	for _, p := range avail {
		if foldName(p.Name) == foldName(name) {
			return p.Name, nil
		}
	}
	return "", fmt.Errorf("所选实例文件不存在或已被其他实例使用")
}
