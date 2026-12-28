//go:build windows

package service

import (
	"fmt"
	"os/exec"
	"strings"
)

func platformOpenDirectory(dir string) error {
	cleanDir := dir
	if strings.HasPrefix(cleanDir, `\\?\UNC\`) {
		candidate := `\\` + strings.TrimPrefix(cleanDir, `\\?\UNC\`)
		if len(candidate) < 248 {
			cleanDir = candidate
		}
	} else if strings.HasPrefix(cleanDir, `\\?\`) {
		candidate := strings.TrimPrefix(cleanDir, `\\?\`)
		if len(candidate) < 248 {
			cleanDir = candidate
		}
	}
	cmd := exec.Command("explorer.exe", cleanDir)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("打开目录失败：%w", err)
	}
	_ = cmd.Process.Release()
	return nil
}
