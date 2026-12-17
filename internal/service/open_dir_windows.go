//go:build windows

package service

import (
	"fmt"
	"os/exec"
)

func platformOpenDirectory(dir string) error {
	cmd := exec.Command("explorer.exe", dir)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("打开目录失败：%w", err)
	}
	_ = cmd.Process.Release()
	return nil
}
