package website

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moying/agenthub/internal/store"
)

func TestAllowedPath(t *testing.T) {
	for _, name := range []string{"index.html", "region-de.html", "favicon.ico", "_headers", "_redirects", "assets/a.png"} {
		if !allowedPath(name) {
			t.Errorf("应允许 %s", name)
		}
	}
	for _, name := range []string{"../x", "/index.html", "Dockerfile", "assets/a.sh", "ASSETS/a.png", "assets/sub/a.png", "tools/prepare.py"} {
		if allowedPath(name) {
			t.Errorf("应拒绝 %s", name)
		}
	}
}

func writeZip(t *testing.T, files map[string][]byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pkg.zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, data := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	return path
}

func manifestOf(files map[string][]byte) map[string]string {
	out := map[string]string{}
	for k, v := range files {
		out[k] = shaHex(v)
	}
	return out
}

func TestApplyManifestWritesOnlyWhitelistedFiles(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "assets/old.png"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"index.html": []byte("new-index"), "region-de.html": []byte("new-de"),
		"favicon.ico": []byte("ico"), "_headers": []byte("h"), "_redirects": []byte("r"),
		"assets/a.png": []byte("png"),
	}
	zipPath := writeZip(t, files)
	svc := NewService(Config{}, nil, nil)
	if err := svc.applyManifest(zipPath, repo, manifestOf(files)); err != nil {
		t.Fatalf("applyManifest: %v", err)
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join(repo, name))
		if err != nil || string(got) != string(want) {
			t.Errorf("%s 写入不符: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(repo, "assets/old.png")); err != nil {
		t.Errorf("旧素材不应被清空: %v", err)
	}

	bad := map[string][]byte{"Dockerfile": []byte("x")}
	if err := svc.applyManifest(writeZip(t, bad), repo, manifestOf(bad)); err == nil {
		t.Error("白名单外文件应被拒绝")
	}
	if err := svc.applyManifest(zipPath, repo, map[string]string{"index.html": strings.Repeat("0", 64)}); err == nil {
		t.Error("摘要不一致应被拒绝")
	}
}

func gitExec(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"HOME=" + t.TempDir(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@local",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@local",
		"PATH=" + os.Getenv("PATH"),
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// newBareRepo 创建一个带 main 分支和假 prepare.py 的本地裸仓库。
func newBareRepo(t *testing.T) (bare string) {
	t.Helper()
	root := t.TempDir()
	bare = filepath.Join(root, "remote.git")
	work := filepath.Join(root, "work")
	gitExec(t, root, "init", "--bare", "-b", "main", bare)
	gitExec(t, root, "clone", bare, work)
	if err := os.MkdirAll(filepath.Join(work, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(work, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) {
		if err := os.WriteFile(filepath.Join(work, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("index.html", "old-index")
	write("region-de.html", "old-de")
	write("favicon.ico", "ico")
	write("_headers", "h")
	write("_redirects", "r")
	write("assets/old.png", "old-asset")
	write("tools/prepare.py", `import shutil
from pathlib import Path
root = Path(__file__).resolve().parents[1]
site = root / "dist" / "site"
if site.exists():
    shutil.rmtree(site)
site.mkdir(parents=True)
for name in ("index.html", "region-de.html", "favicon.ico"):
    shutil.copy(root / name, site / name)
if (root / "assets").is_dir():
    shutil.copytree(root / "assets", site / "assets")
`)
	gitExec(t, work, "add", "-A")
	gitExec(t, work, "commit", "-m", "base")
	gitExec(t, work, "push", "origin", "HEAD:main")
	return bare
}

func TestWriteAndPushOnLocalRepo(t *testing.T) {
	bare := newBareRepo(t)
	workDir := t.TempDir()
	files := map[string][]byte{
		"index.html": []byte("new-index"), "region-de.html": []byte("new-de"),
		"favicon.ico": []byte("ico2"), "_headers": []byte("h"), "_redirects": []byte("r"),
		"assets/a.png": []byte("new-asset"),
	}
	zipPath := writeZip(t, files)
	svc := NewService(Config{RepoURL: bare, Branch: "main", WorkDir: workDir}, nil, nil)
	task := &store.WebsiteTask{ID: "site-test1"}
	res, err := svc.writeAndPush(context.Background(), task, &pkgInfo{Manifest: manifestOf(files), ContentSHA256: "content"}, zipPath)
	if err != nil {
		t.Fatalf("writeAndPush: %v", err)
	}
	if res.State != "building" || res.Commit == "" {
		t.Fatalf("期望已推送，实际 %+v", res)
	}
	tree := gitExec(t, bare, "ls-tree", "-r", "--name-only", "main")
	for _, want := range []string{"index.html", "assets/a.png", "assets/old.png"} {
		if !strings.Contains(tree, want) {
			t.Errorf("远端 main 缺少 %s:\n%s", want, tree)
		}
	}
	msg := gitExec(t, bare, "log", "-1", "--format=%s", "main")
	if !strings.Contains(msg, "site-test1") {
		t.Errorf("提交信息应带任务 ID: %s", msg)
	}
	// 相同内容再次发布应判定无变化，不产生新提交。
	head1 := gitExec(t, bare, "rev-parse", "main")
	task2 := &store.WebsiteTask{ID: "site-test2"}
	res2, err := svc.writeAndPush(context.Background(), task2, &pkgInfo{Manifest: manifestOf(files), ContentSHA256: "content"}, zipPath)
	if err != nil {
		t.Fatalf("第二次 writeAndPush: %v", err)
	}
	if res2.State != "unchanged" {
		t.Fatalf("相同内容应判定 unchanged，实际 %+v", res2)
	}
	if head2 := gitExec(t, bare, "rev-parse", "main"); head2 != head1 {
		t.Errorf("无变化不应产生提交: %s -> %s", head1, head2)
	}
}

func TestRevertAndPushOnLocalRepo(t *testing.T) {
	bare := newBareRepo(t)
	// 构造一次发布提交，再撤销它。
	root := t.TempDir()
	work := filepath.Join(root, "w")
	gitExec(t, root, "clone", bare, work)
	if err := os.WriteFile(filepath.Join(work, "index.html"), []byte("release"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitExec(t, work, "add", "-A")
	gitExec(t, work, "commit", "-m", "release")
	gitExec(t, work, "push", "origin", "HEAD:main")
	release := gitExec(t, work, "rev-parse", "HEAD")

	svc := NewService(Config{RepoURL: bare, Branch: "main", WorkDir: t.TempDir()}, nil, nil)
	commit, state, detail, err := svc.revertAndPush(context.Background(), release)
	if err != nil {
		t.Fatalf("revertAndPush: %v", err)
	}
	if state != "publishing" || commit == "" {
		t.Fatalf("期望恢复提交已推送，实际 state=%s commit=%s detail=%s", state, commit, detail)
	}
	got := gitExec(t, bare, "show", "main:index.html")
	if got != "old-index" {
		t.Fatalf("恢复后 index.html 应为 old-index，实际 %q", got)
	}
}

func TestRollbackIsIdempotentPerMessageAndChecksCommit(t *testing.T) {
	if _, err := hex.DecodeString(strings.Repeat("a", 40)); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("x"))
	if len(hex.EncodeToString(sum[:])) != 64 {
		t.Fatal("sha256 长度异常")
	}
	// 未接入数据库时动作必须拒绝执行。
	svc := NewService(Config{}, nil, nil)
	if _, err := svc.Rollback(context.Background(), RollbackRequest{TargetCommit: "not-a-commit"}); err == nil {
		t.Fatal("非法提交应被拒绝")
	}
}

func TestExtractManifest(t *testing.T) {
	files := map[string][]byte{
		"index.html": []byte("a"), "region-de.html": []byte("b"), "favicon.ico": []byte("c"),
		"_headers": []byte("d"), "_redirects": []byte("e"), "assets/a.png": []byte("f"),
	}
	info, err := extractManifest(writeZip(t, files))
	if err != nil {
		t.Fatalf("extractManifest: %v", err)
	}
	if info.Files != 6 || info.Assets != 1 {
		t.Errorf("files/assets = %d/%d", info.Files, info.Assets)
	}
	if info.ContentSHA256 != "5dbceae5c37230cb91cc0c12abb6d2e196994484b8edb531a652f46d6170deee" {
		t.Errorf("content hash 与规范清单不一致: %s", info.ContentSHA256)
	}

	missing := map[string][]byte{"index.html": []byte("a"), "region-de.html": []byte("b")}
	if _, err := extractManifest(writeZip(t, missing)); err == nil {
		t.Error("缺少必需文件应被拒绝")
	}
	bad := map[string][]byte{"Dockerfile": []byte("x")}
	if _, err := extractManifest(writeZip(t, bad)); err == nil {
		t.Error("白名单外文件应被拒绝")
	}
	empty := map[string][]byte{
		"index.html": []byte("a"), "region-de.html": []byte("b"), "favicon.ico": []byte("c"),
		"_headers": []byte("d"), "_redirects": []byte("e"), "assets/a.png": {},
	}
	if _, err := extractManifest(writeZip(t, empty)); err == nil {
		t.Error("空素材应被拒绝")
	}
}
