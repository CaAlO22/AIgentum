package mem

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreCRUD(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.json")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	// 新库应创建空文件
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("store file not created: %v", err)
	}

	// Add
	e1, err := s.Add(KindPreference, "用户偏好深色主题")
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if e1.ID == "" || e1.Kind != KindPreference {
		t.Fatalf("bad entry: %+v", e1)
	}
	if _, err := s.Add("", "默认 kind 为 fact"); err != nil {
		t.Fatalf("Add default kind: %v", err)
	}
	if _, err := s.Add(KindFact, "  "); err == nil {
		t.Fatal("empty content should be rejected")
	}
	if _, err := s.Add("bogus", "x"); err == nil {
		t.Fatal("invalid kind should be rejected")
	}

	// Update
	if _, err := s.Update(e1.ID, "", "用户偏好浅色主题"); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got := s.List(); len(got) != 2 || got[0].Content != "用户偏好浅色主题" {
		t.Fatalf("update not applied: %+v", got)
	}
	if _, err := s.Update("m999", "", "x"); err == nil {
		t.Fatal("update unknown id should fail")
	}

	// Delete
	if ok, _ := s.Delete(e1.ID); !ok {
		t.Fatal("delete should succeed")
	}
	if ok, _ := s.Delete(e1.ID); ok {
		t.Fatal("delete twice should not succeed")
	}
	if got := s.List(); len(got) != 1 {
		t.Fatalf("expected 1 entry after delete, got %d", len(got))
	}

	// 持久化：重开后条目仍在
	s2, err := OpenStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got := s2.List(); len(got) != 1 {
		t.Fatalf("expected persisted 1 entry, got %d", len(got))
	}
}

func TestReplaceEnvironment(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "memory.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	if _, err := s.Add(KindEnvironment, "旧环境信息"); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := s.Add(KindFact, "用户在北京"); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := s.ReplaceEnvironment("新环境信息"); err != nil {
		t.Fatalf("ReplaceEnvironment: %v", err)
	}
	env := s.Environment()
	if len(env) != 1 || env[0].Content != "新环境信息" {
		t.Fatalf("environment entries should be replaced: %+v", env)
	}
	if got := s.List(); len(got) != 2 {
		t.Fatalf("non-environment entries must survive, got %d entries", len(got))
	}
}

func TestProjectMemory(t *testing.T) {
	dir := t.TempDir()
	if got := LoadProjectMemory(dir); got != "" {
		t.Fatalf("expected empty project memory, got %q", got)
	}
	if err := AppendProjectMemory(dir, "## 规范\n- 提交信息用中文"); err != nil {
		t.Fatalf("AppendProjectMemory: %v", err)
	}
	if err := AppendProjectMemory(dir, "## 教训\n- 先读后写"); err != nil {
		t.Fatalf("AppendProjectMemory: %v", err)
	}
	got := LoadProjectMemory(dir)
	if !strings.Contains(got, "## 规范") || !strings.Contains(got, "## 教训") {
		t.Fatalf("append lost content:\n%s", got)
	}
	if err := OverwriteProjectMemory(dir, "全量覆写"); err != nil {
		t.Fatalf("OverwriteProjectMemory: %v", err)
	}
	if got := LoadProjectMemory(dir); got != "全量覆写" {
		t.Fatalf("overwrite failed: %q", got)
	}
}

func TestSearchRAG(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "memory.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	entries := []struct{ kind, content string }{
		{KindPreference, "用户偏好使用 VS Code 编辑器，主题为深色"},
		{KindFact, "用户所在城市是北京，时区 Asia/Shanghai"},
		{KindFact, "The user prefers concise English replies in code reviews"},
		{KindEnvironment, "Environment check: OS windows/amd64, git 2.45, go 1.22"},
	}
	for _, e := range entries {
		if _, err := s.Add(e.kind, e.content); err != nil {
			t.Fatalf("Add: %v", err)
		}
	}

	// 中文查询命中中文条目（CJK bigram 生效）
	hits := s.Search("用户喜欢什么编辑器", 3)
	if len(hits) == 0 || !strings.Contains(hits[0].Content, "VS Code") {
		t.Fatalf("Chinese query should hit the editor preference, got: %+v", hits)
	}
	// 英文查询命中英文条目
	hits = s.Search("code review reply language", 3)
	if len(hits) == 0 || !strings.Contains(hits[0].Content, "concise English") {
		t.Fatalf("English query should hit the review preference, got: %+v", hits)
	}
	// 环境查询命中环境条目
	hits = s.Search("go version installed", 3)
	if len(hits) == 0 || !strings.Contains(hits[0].Content, "go 1.22") {
		t.Fatalf("env query should hit environment entry, got: %+v", hits)
	}
	// 无关查询不返回噪音
	if hits := s.Search("量子纠缠与黑洞熵增的哲学意涵", 3); len(hits) > 0 {
		t.Fatalf("unrelated query should return no hits, got: %+v", hits)
	}
	// 过短查询跳过检索
	if hits := s.Search("go", 3); len(hits) > 0 {
		t.Fatalf("single-token query should be skipped, got: %+v", hits)
	}
	// Top-N 截断
	hits = s.Search("用户 偏好 编辑器 城市", 1)
	if len(hits) > 1 {
		t.Fatalf("limit=1 should return at most 1 hit, got %d", len(hits))
	}
	// 写操作后索引失效并重建
	if _, err := s.Add(KindFact, "用户偏好 Rust 语言"); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if hits := s.Search("rust 语言偏好", 3); len(hits) == 0 || !strings.Contains(hits[0].Content, "Rust") {
		t.Fatalf("search after mutation should see new entry, got: %+v", hits)
	}
}

func TestSearchAdaptive(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "memory.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	// 5 条高度相关的记忆：查询命中后分数接近，第 4、5 条应被扩展选入。
	similar := []string{
		"用户偏好使用 Go 语言编写后端服务",
		"用户偏好使用 Go 语言编写命令行工具",
		"用户偏好使用 Go 语言处理并发任务",
		"用户偏好使用 Go 语言做单元测试",
		"用户偏好使用 Go 语言管理依赖",
	}
	for _, c := range similar {
		if _, err := s.Add(KindPreference, c); err != nil {
			t.Fatalf("Add: %v", err)
		}
	}
	// 一条明显弱相关的记忆：分数低，不应被选入。
	if _, err := s.Add(KindFact, "用户养了一只猫"); err != nil {
		t.Fatalf("Add: %v", err)
	}

	hits := s.SearchAdaptive("用户偏好 Go 语言的使用场景")
	if len(hits) < 3 {
		t.Fatalf("adaptive search should return at least 3 hits, got %d", len(hits))
	}
	if len(hits) > 5 {
		t.Fatalf("adaptive search should return at most 5 hits, got %d", len(hits))
	}
	for _, h := range hits {
		if h.Content == "用户养了一只猫" {
			t.Fatalf("weakly related entry should not be selected: %+v", hits)
		}
	}
}

func TestSearchAdaptiveFewHits(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "memory.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	// 只有一条相关记忆：有多少取多少，不硬凑。
	if _, err := s.Add(KindFact, "用户在上海工作"); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := s.Add(KindFact, "The quick brown fox jumps over the lazy dog far away"); err != nil {
		t.Fatalf("Add: %v", err)
	}
	hits := s.SearchAdaptive("用户在哪个城市工作")
	if len(hits) != 1 || !strings.Contains(hits[0].Content, "上海") {
		t.Fatalf("expected exactly 1 hit about Shanghai, got: %+v", hits)
	}
	// 无关查询：零命中。
	if hits := s.SearchAdaptive("quantum entanglement philosophy"); len(hits) > 0 {
		t.Fatalf("unrelated query should return no hits, got: %+v", hits)
	}
}

func TestCheckEnvironment(t *testing.T) {
	report := CheckEnvironment(t.TempDir())
	for _, want := range []string{"OS:", "CPU cores:"} {
		if !strings.Contains(report, want) {
			t.Fatalf("environment report missing %q:\n%s", want, report)
		}
	}
}
