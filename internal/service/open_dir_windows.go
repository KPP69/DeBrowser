//go:build windows

package service

import (
	"fmt"
	"os/exec"
)

func platformOpenDirectory(dir string) error {
	if err := exec.Command("explorer.exe", dir).Start(); err != nil {
		return fmt.Errorf("打开目录失败：%w", err)
	}
	return nil
}
