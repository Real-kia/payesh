package privd

import (
	"os"
	"path/filepath"
)

func NodeModuleCapabilities(root string) []string {
	var capabilities []string
	if _, err := os.Stat(filepath.Join(root, "sys/fs/cgroup/cgroup.controllers")); err == nil {
		capabilities = append(capabilities, "cgroup-v2")
	}
	for _, tool := range []struct{ binary, capability string }{
		{"nft", "nftables-counters"}, {"tc", "tc"},
	} {
		for _, path := range []string{"usr/sbin", "usr/bin", "sbin", "bin"} {
			info, err := os.Stat(filepath.Join(root, path, tool.binary))
			if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
				capabilities = append(capabilities, tool.capability)
				break
			}
		}
	}
	return capabilities
}
