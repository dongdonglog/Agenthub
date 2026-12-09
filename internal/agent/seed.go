package agent

import (
	"io"
	"os"
	"path/filepath"
	"strings"
)

// SeedSkills 在目标目录为空时，把随仓库发布的技能复制过去。
//
// @remarks 只在目标目录不存在或为空时执行，避免覆盖管理台里改过的内容。
// 返回复制的文件数；源目录缺失时返回 0。
func SeedSkills(srcDir, dstDir string) (int, error) {
	if srcDir == "" || dstDir == "" {
		return 0, nil
	}
	if entries, err := os.ReadDir(dstDir); err == nil && len(entries) > 0 {
		return 0, nil
	}
	if _, err := os.Stat(srcDir); err != nil {
		return 0, nil
	}

	copied := 0
	err := filepath.WalkDir(srcDir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		src, err := os.Open(path)
		if err != nil {
			return err
		}
		dst, err := os.Create(target)
		if err != nil {
			return err
		}
		if _, err := io.Copy(dst, src); err != nil {
			dst.Close()
			return err
		}
		src.Close()
		if err := dst.Close(); err != nil {
			return err
		}
		copied++
		return nil
	})
	return copied, err
}

// MergeSkills 把 srcDir 中「目标不存在」的技能补进 dstDir，已存在的一律跳过。
//
// @remarks SeedSkills 只在目标为空时复制，适合首次部署；但飞书技能是随镜像
// 版本更新的，而管理台目录里早已有其它技能，两者需要共存。这里逐项判断：
// 管理台改过或删过的技能不会被覆盖，只在缺失时补齐。
// 返回补进来的技能条目数（顶层目录/文件个数）。
func MergeSkills(srcDir, dstDir string) (int, error) {
	if srcDir == "" || dstDir == "" {
		return 0, nil
	}
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return 0, err
	}

	added := 0
	for _, entry := range entries {
		name := entry.Name()
		// 跳过隐藏项与说明文件，与管理台的技能枚举规则保持一致
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "README.md" {
			continue
		}
		target := filepath.Join(dstDir, name)
		if _, statErr := os.Stat(target); statErr == nil {
			continue // 已存在，保留管理台的版本
		}
		if copyErr := copyTree(filepath.Join(srcDir, name), target); copyErr != nil {
			return added, copyErr
		}
		added++
	}
	return added, nil
}

// copyTree 递归复制文件或目录。
func copyTree(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if info.IsDir() {
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return err
		}
		children, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, child := range children {
			if err := copyTree(filepath.Join(src, child.Name()), filepath.Join(dst, child.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
