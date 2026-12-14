package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/KPP69/DeBrowser/internal/model"
)

// Instance-file creation modes for CreateInstanceInput.ProfileMode.
const (
	ProfileModeDefault  = "default"
	ProfileModeCustom   = "custom"
	ProfileModeExisting = "existing"
)

// Instance-file actions for UpdateInstanceInput.ProfileAction.
const (
	ProfileActionNone   = ""
	ProfileActionRename = "rename"
	ProfileActionSwap   = "swap"
)

func (s *InstanceService) rollbackCreatedDir(abs string) {
	if abs == "" {
		return
	}
	if err := os.Remove(abs); err != nil {
		s.log.Warn("rollback of a newly created profile directory failed", "dir", abs, "error", err)
	}
}

func (s *InstanceService) renameProfileDirLocked(c context.Context, inst model.Instance, newName string) (string, func() error, error) {
	if err := s.validateProfileName(newName); err != nil {
		return "", nil, err
	}
	oldFolder := profileFolder(inst.UserDataDir)
	if oldFolder == "" {
		return "", nil, fmt.Errorf("实例文件路径异常，无法重命名")
	}
	if oldFolder == newName {
		return inst.UserDataDir, func() error { return nil }, nil
	}
	taken, err := s.profileFolderTaken(c, newName, foldName(oldFolder))
	if err != nil {
		return "", nil, err
	}
	if taken {
		return "", nil, fmt.Errorf("目标实例文件名称 %q 已存在，无法重命名", newName)
	}
	src := filepath.Join(s.layout.Profiles, oldFolder)
	dst := filepath.Join(s.layout.Profiles, newName)
	_, lerr := os.Lstat(src)
	switch {
	case lerr == nil:
		if _, verr := s.verifiedProfileTarget(inst.UserDataDir); verr != nil {
			return "", nil, fmt.Errorf("实例文件无法安全访问：%w", verr)
		}
		if err := os.Rename(src, dst); err != nil {
			return "", nil, fmt.Errorf("重命名实例文件失败：%w", err)
		}
		return "profiles/" + newName, func() error { return os.Rename(dst, src) }, nil
	case errors.Is(lerr, os.ErrNotExist):
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return "", nil, fmt.Errorf("重命名实例文件失败：%w", err)
		}
		return "profiles/" + newName, func() error { return os.Remove(dst) }, nil
	default:
		return "", nil, fmt.Errorf("实例文件无法访问：%w", lerr)
	}
}

func validateProfileComponent(comp string) error {
	if comp == "" || comp == "." || comp == ".." {
		return fmt.Errorf("数据目录包含无效的路径组件")
	}
	if strings.ContainsAny(comp, "<>:\"|?*\\") {
		return fmt.Errorf("数据目录组件 %q 包含不允许的字符", comp)
	}
	for _, r := range comp {
		if r < 0x20 {
			return fmt.Errorf("数据目录组件 %q 包含控制字符", comp)
		}
	}
	if strings.HasSuffix(comp, ".") || strings.HasSuffix(comp, " ") {
		return fmt.Errorf("数据目录组件 %q 不能以点或空格结尾", comp)
	}
	base, _, _ := strings.Cut(comp, ".")
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9",
		"COM¹", "COM²", "COM³", "LPT¹", "LPT²", "LPT³":
		return fmt.Errorf("数据目录组件 %q 是 Windows 保留设备名", comp)
	}
	return nil
}
