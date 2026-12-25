package mihomo

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"

	"github.com/KPP69/DeBrowser/internal/winfs"
)

//go:embed rules/cn_domain.mrs
var embeddedCNDomainMRS []byte

//go:embed rules/cn_ip.mrs
var embeddedCNIPMRS []byte

type embeddedRuleFile struct {
	name string
	data []byte
}

var embeddedRuleFiles = []embeddedRuleFile{
	{name: "cn_domain.mrs", data: embeddedCNDomainMRS},
	{name: "cn_ip.mrs", data: embeddedCNIPMRS},
}

// EnsureRuleFiles extracts the embedded MetaCubeX CN-Direct .mrs rule-set files
// into <workdir>/rules/ atomically when missing or mismatched by SHA-256.
func EnsureRuleFiles(workdir string) error {
	rulesDir := filepath.Join(workdir, "rules")
	if err := os.MkdirAll(rulesDir, 0o750); err != nil {
		return fmt.Errorf("创建代理规则目录失败：%w", err)
	}
	for _, rf := range embeddedRuleFiles {
		dst := filepath.Join(rulesDir, rf.name)
		wantSum := sha256Hex(rf.data)
		if curSum, err := sha256FileHex(dst); err == nil && curSum == wantSum {
			continue
		}
		if err := winfs.WritePrivateFileAtomic(dst, rf.data); err != nil {
			return fmt.Errorf("写入代理规则文件 %s 失败：%w", rf.name, err)
		}
	}
	return nil
}
