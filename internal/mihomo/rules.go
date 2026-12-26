package mihomo

import (
	"bytes"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
)

//go:embed rules/cn_domain.mrs
var embeddedCNDomainMRS []byte

//go:embed rules/cn_ip.mrs
var embeddedCNIPMRS []byte

// EnsureRules materializes the embedded offline CN rulesets into
// <workdir>/rules/ so Mihomo rule-providers can load them without network access.
func EnsureRules(workdir string) error {
	rulesDir := filepath.Join(workdir, "rules")
	if err := os.MkdirAll(rulesDir, 0o750); err != nil {
		return fmt.Errorf("创建分流规则目录失败：%w", err)
	}
	files := []struct {
		name string
		data []byte
	}{
		{name: "cn_domain.mrs", data: embeddedCNDomainMRS},
		{name: "cn_ip.mrs", data: embeddedCNIPMRS},
	}
	for _, f := range files {
		dst := filepath.Join(rulesDir, f.name)
		if existing, err := os.ReadFile(dst); err == nil && bytes.Equal(existing, f.data) {
			continue
		}
		tmpFile, err := os.CreateTemp(rulesDir, f.name+".*.tmp")
		if err != nil {
			return fmt.Errorf("创建临时分流规则 %s 失败：%w", f.name, err)
		}
		tmp := tmpFile.Name()
		if _, err := tmpFile.Write(f.data); err != nil {
			_ = tmpFile.Close()
			_ = os.Remove(tmp)
			return fmt.Errorf("写入分流规则 %s 失败：%w", f.name, err)
		}
		if err := tmpFile.Chmod(0o640); err != nil {
			_ = tmpFile.Close()
			_ = os.Remove(tmp)
			return fmt.Errorf("设置分流规则权限 %s 失败：%w", f.name, err)
		}
		if err := tmpFile.Close(); err != nil {
			_ = os.Remove(tmp)
			return fmt.Errorf("关闭分流规则 %s 失败：%w", f.name, err)
		}
		if err := os.Rename(tmp, dst); err != nil {
			_ = os.Remove(tmp)
			return fmt.Errorf("保存分流规则 %s 失败：%w", f.name, err)
		}
	}
	return nil
}
