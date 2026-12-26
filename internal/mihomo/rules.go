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
		tmp := dst + ".tmp"
		if err := os.WriteFile(tmp, f.data, 0o640); err != nil {
			return fmt.Errorf("写入分流规则 %s 失败：%w", f.name, err)
		}
		if err := os.Rename(tmp, dst); err != nil {
			_ = os.Remove(tmp)
			return fmt.Errorf("保存分流规则 %s 失败：%w", f.name, err)
		}
	}
	return nil
}
