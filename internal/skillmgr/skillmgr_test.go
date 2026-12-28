package skillmgr

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const goodSkill = "---\nname: demo\ndescription: 演示技能\n---\n\n# Demo\n"

type fixture struct {
	svc    *Service
	root   string
	backup string
}

func newFixture(t *testing.T, chat, sender, text string, batch []string) fixture {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "skills")
	backup := filepath.Join(base, "skill-backups")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	lookup := func(_ context.Context, externalID string) (string, string, string, bool, error) {
		if externalID != "om_cmd" {
			return "", "", "", false, nil
		}
		return chat, sender, text, true, nil
	}
	svc := NewService(Config{
		Root:              root,
		BackupDir:         backup,
		UpdateChats:       []string{"chat_ok"},
		UpdateUsers:       []string{"user_ok"},
		CommandMessageIDs: batch,
	}, lookup, nil, nil)
	return fixture{svc: svc, root: root, backup: backup}
}

func TestSaveNewSkillAndPartialUpdate(t *testing.T) {
	f := newFixture(t, "chat_ok", "user_ok", "请更新这个 skills", []string{"om_cmd"})
	ctx := context.Background()
	res, err := f.svc.Save(ctx, SaveRequest{
		CommandMessageID: "om_cmd", Name: "demo",
		Files: map[string]string{"SKILL.md": goodSkill, "references/a.md": "hello"},
	})
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if len(res.Added) != 2 || res.Changed != nil || res.Backup != "" {
		t.Fatalf("首次创建结果不对: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(f.root, "demo", "references/a.md")); err != nil {
		t.Fatalf("参考文件未写入: %v", err)
	}

	res, err = f.svc.Save(ctx, SaveRequest{
		CommandMessageID: "om_cmd", Name: "demo",
		Files:  map[string]string{"references/b.md": "b"},
		Remove: []string{"references/a.md"},
	})
	if err != nil {
		t.Fatalf("更新: %v", err)
	}
	if len(res.Added) != 1 || len(res.Removed) != 1 || res.Backup == "" {
		t.Fatalf("更新结果不对: %+v", res)
	}
	if res.Added[0] != "references/b.md" || res.Removed[0] != "references/a.md" {
		t.Fatalf("增删列表不对: %+v", res)
	}
	if _, err := os.Stat(res.Backup); err != nil {
		t.Fatalf("备份文件不存在: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.root, "demo", "references/a.md")); !os.IsNotExist(err) {
		t.Fatalf("应已删除 references/a.md")
	}
	if _, err := os.Stat(filepath.Join(f.root, "demo", "references/b.md")); err != nil {
		t.Fatalf("应写入 references/b.md")
	}
}

func TestSaveRejectsInvalid(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		req  SaveRequest
		ch   string
		text string
	}{
		{"越界技能名", SaveRequest{CommandMessageID: "om_cmd", Name: "../evil", Files: map[string]string{"SKILL.md": goodSkill}}, "chat_ok", "更新技能"},
		{"隐藏技能名", SaveRequest{CommandMessageID: "om_cmd", Name: ".system", Files: map[string]string{"SKILL.md": goodSkill}}, "chat_ok", "更新技能"},
		{"越界文件路径", SaveRequest{CommandMessageID: "om_cmd", Name: "demo", Files: map[string]string{"../x.md": "x"}}, "chat_ok", "更新技能"},
		{"不支持扩展名", SaveRequest{CommandMessageID: "om_cmd", Name: "demo", Files: map[string]string{"x.bin": "x"}}, "chat_ok", "更新技能"},
		{"缺少SKILL.md", SaveRequest{CommandMessageID: "om_cmd", Name: "demo", Files: map[string]string{"references/a.md": "x"}}, "chat_ok", "更新技能"},
		{"frontmatter不一致", SaveRequest{CommandMessageID: "om_cmd", Name: "demo", Files: map[string]string{"SKILL.md": "---\nname: other\ndescription: x\n---\n"}}, "chat_ok", "更新技能"},
		{"frontmatter缺描述", SaveRequest{CommandMessageID: "om_cmd", Name: "demo", Files: map[string]string{"SKILL.md": "---\nname: demo\ndescription: \"\"\n---\n"}}, "chat_ok", "更新技能"},
		{"删除SKILL.md", SaveRequest{CommandMessageID: "om_cmd", Name: "demo", Remove: []string{"SKILL.md"}}, "chat_ok", "更新技能"},
		{"空请求", SaveRequest{CommandMessageID: "om_cmd", Name: "demo"}, "chat_ok", "更新技能"},
		{"无技能关键词", SaveRequest{CommandMessageID: "om_cmd", Name: "demo", Files: map[string]string{"SKILL.md": goodSkill}}, "chat_ok", "帮我看看日报"},
		{"群不在白名单", SaveRequest{CommandMessageID: "om_cmd", Name: "demo", Files: map[string]string{"SKILL.md": goodSkill}}, "chat_other", "更新技能"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, tc.ch, "user_ok", tc.text, []string{"om_cmd"})
			if _, err := f.svc.Save(ctx, tc.req); err == nil {
				t.Fatalf("应拒绝: %+v", tc.req)
			}
		})
	}

	f := newFixture(t, "chat_ok", "user_other", "更新技能", []string{"om_cmd"})
	if _, err := f.svc.Save(ctx, SaveRequest{CommandMessageID: "om_cmd", Name: "demo", Files: map[string]string{"SKILL.md": goodSkill}}); err == nil {
		t.Fatal("未授权发送者应被拒绝")
	}
	f = newFixture(t, "chat_ok", "user_ok", "更新技能", []string{"om_other"})
	if _, err := f.svc.Save(ctx, SaveRequest{CommandMessageID: "om_cmd", Name: "demo", Files: map[string]string{"SKILL.md": goodSkill}}); err == nil {
		t.Fatal("命令消息不属于本批消息时应被拒绝")
	}
	f = newFixture(t, "chat_ok", "user_ok", "更新技能", nil)
	if _, err := f.svc.Save(ctx, SaveRequest{CommandMessageID: "om_cmd", Name: "demo", Files: map[string]string{"SKILL.md": goodSkill}}); err != nil {
		t.Fatalf("无本批限制时应允许: %v", err)
	}
}

func TestReadListAndSymlinkReject(t *testing.T) {
	f := newFixture(t, "chat_ok", "user_ok", "更新技能", nil)
	ctx := context.Background()
	if _, err := f.svc.Save(ctx, SaveRequest{CommandMessageID: "om_cmd", Name: "demo", Files: map[string]string{"SKILL.md": goodSkill}}); err != nil {
		t.Fatal(err)
	}
	got, err := f.svc.Read(ctx, "demo", "")
	if err != nil || got != goodSkill {
		t.Fatalf("read: %v %q", err, got)
	}
	items, err := f.svc.List(ctx)
	if err != nil || len(items) != 1 || items[0].Name != "demo" || !strings.Contains(items[0].Description, "演示") {
		t.Fatalf("list: %+v %v", items, err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(f.root, "demo", "link.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Save(ctx, SaveRequest{CommandMessageID: "om_cmd", Name: "demo", Files: map[string]string{"references/x.md": "x"}}); err == nil {
		t.Fatal("技能目录含符号链接时应拒绝修改")
	}
}
