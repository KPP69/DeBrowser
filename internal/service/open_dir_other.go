//go:build !windows

package service

import "fmt"

func platformOpenDirectory(string) error {
	return fmt.Errorf("当前平台不支持打开系统资源管理器")
}
