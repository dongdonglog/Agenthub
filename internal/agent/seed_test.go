package agent_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/moying/agenthub/internal/agent"
)

func TestSeedSkillsCopiesWhenEmpty(t *testing.T) {
	src := t.TempDir()
	dst := filepath.Join(t.TempDir(), "skills")
	if err := os.MkdirAll(filepath.Join(src, "demo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "demo", "SKILL.md"), []byte("---\nname: demo\n---\n正文"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "flat.md"), []byte("# 扁平\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	copied, err := agent.SeedSkills(src, dst)
	if err != nil {
		t.Fatal(err)
	}
	if copied != 2 {
		t.Fatalf("copied = %d", copied)
	}
	if _, err := os.Stat(filepath.Join(dst, "demo", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
}

func TestSeedSkillsSkipsNonEmpty(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()
	_ = os.WriteFile(filepath.Join(src, "a.md"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(dst, "keep.md"), []byte("keep"), 0o644)

	copied, err := agent.SeedSkills(src, dst)
	if err != nil {
		t.Fatal(err)
	}
	if copied != 0 {
		t.Fatalf("目标非空时不应复制，copied = %d", copied)
	}
	if _, err := os.Stat(filepath.Join(dst, "a.md")); err == nil {
		t.Fatal("不应写入新文件")
	}
}

// TestMergeSkillsAddsOnlyMissing 守住「只补缺失、不覆盖已有」。
//
// @remarks 飞书技能随镜像更新，而管理台目录里已经有运维技能。
// 如果合并时覆盖，管理台里改过的技能会被镜像版本悄悄冲掉。
func TestMergeSkillsAddsOnlyMissing(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	dst := filepath.Join(root, "dst")

	write := func(dir, rel, body string) {
		t.Helper()
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 源：一个已存在的技能（内容与目标不同）+ 一个新技能 + 一个说明文件
	write(src, "lark-doc/SKILL.md", "镜像版本")
	write(src, "lark-doc/references/a.md", "ref")
	write(src, "lark-im/SKILL.md", "新技能")
	write(src, "README.md", "说明")
	write(src, ".hidden/SKILL.md", "隐藏")

	// 目标：管理台里已改过的 lark-doc
	write(dst, "lark-doc/SKILL.md", "管理台改过的版本")
	write(dst, "sre-oncall/SKILL.md", "运维技能")

	merged, err := agent.MergeSkills(src, dst)
	if err != nil {
		t.Fatalf("MergeSkills: %v", err)
	}
	if merged != 1 {
		t.Fatalf("应只补 1 个技能，实际 %d", merged)
	}

	// 已存在的技能不得被覆盖
	body, err := os.ReadFile(filepath.Join(dst, "lark-doc", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "管理台改过的版本" {
		t.Fatalf("已存在的技能被覆盖: %q", body)
	}
	// 新技能补齐，含子目录
	if _, err := os.Stat(filepath.Join(dst, "lark-im", "SKILL.md")); err != nil {
		t.Fatalf("新技能未补齐: %v", err)
	}
	// 说明文件与隐藏目录不入技能目录
	if _, err := os.Stat(filepath.Join(dst, "README.md")); err == nil {
		t.Fatal("README.md 不应被当作技能复制")
	}
	if _, err := os.Stat(filepath.Join(dst, ".hidden")); err == nil {
		t.Fatal("隐藏目录不应被复制")
	}
	// 原有运维技能保留
	if _, err := os.Stat(filepath.Join(dst, "sre-oncall", "SKILL.md")); err != nil {
		t.Fatalf("原有技能被删除: %v", err)
	}
}

// TestMergeSkillsMissingSource 守住源目录不存在时不报错。
func TestMergeSkillsMissingSource(t *testing.T) {
	root := t.TempDir()
	merged, err := agent.MergeSkills(filepath.Join(root, "nope"), filepath.Join(root, "dst"))
	if err != nil || merged != 0 {
		t.Fatalf("源缺失应静默返回，实际 merged=%d err=%v", merged, err)
	}
}
