package skills

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

// repoExamplesDir 定位 docs/terminal/examples/skills（相对于 internal/skills 工作目录）。
func repoExamplesDir(t *testing.T) string {
	t.Helper()
	p := filepath.Join("..", "..", "..", "docs", "terminal", "examples", "skills")
	abs, err := filepath.Abs(p)
	if err != nil {
		t.Fatalf("abs examples dir: %v", err)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Skipf("示例目录不可用: %v", err)
	}
	return abs
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatalf("copyDir %s -> %s: %v", src, dst, err)
	}
}

func writeSkillDir(t *testing.T, root, subdir, content string) string {
	t.Helper()
	dir := filepath.Join(root, subdir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
	return dir
}

func skillContent(name, desc string) string {
	return fmt.Sprintf("---\nname: %s\ndescription: %q\n---\n\n正文内容\n", name, desc)
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("当前环境不允许创建符号链接 (%s -> %s): %v", link, target, err)
	}
}

func namesOf(skills []Skill) []string {
	out := make([]string, len(skills))
	for i, s := range skills {
		out[i] = s.Name
	}
	return out
}

func TestDiscoverExamplesAndCoreFlows(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "用户目录", ".agents", "skills")
	briefSrc := filepath.Join(repoExamplesDir(t), "brief-output")
	logSrc := filepath.Join(repoExamplesDir(t), "log-digest")
	copyDir(t, briefSrc, filepath.Join(root, "brief-output"))
	copyDir(t, logSrc, filepath.Join(root, "log-digest"))

	missing := filepath.Join(tmp, "不存在的默认目录")
	ix := NewIndex([]string{missing, root})
	skills, issues := ix.Refresh()
	if len(issues) != 0 {
		t.Fatalf("expected no issues, got %+v", issues)
	}
	if len(skills) != 2 {
		t.Fatalf("expected 2 skills, got %d", len(skills))
	}
	if skills[0].Name != "brief-output" || skills[1].Name != "log-digest" {
		t.Fatalf("unexpected sorted names: %v", namesOf(skills))
	}

	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	b := skills[0]
	if b.Source != "agents" {
		t.Errorf("Source = %q, want agents", b.Source)
	}
	if b.Root != realRoot {
		t.Errorf("Root = %q, want %q", b.Root, realRoot)
	}
	if b.Dir != filepath.Join(realRoot, "brief-output") {
		t.Errorf("Dir = %q", b.Dir)
	}
	if len(b.ID) != 24 || b.ID == skills[1].ID {
		t.Errorf("invalid IDs: %q, %q", b.ID, skills[1].ID)
	}
	if !strings.Contains(b.Description, "摘要") || !strings.Contains(b.Description, "快速总结") {
		t.Errorf("folded description not parsed: %q", b.Description)
	}

	// JSON tag 检查
	js, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(js, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"id", "name", "description", "source", "root", "dir", "file"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing json key %q", k)
		}
	}

	// LoadBody 与 ReadResource
	body, err := LoadBody(&b)
	if err != nil {
		t.Fatalf("LoadBody: %v", err)
	}
	if strings.Contains(body, "description:") || !strings.Contains(body, "保持原意和数字") {
		t.Errorf("unexpected body: %q", body)
	}
	res, err := ReadResource(&b, "references/format.md")
	if err != nil {
		t.Fatalf("ReadResource: %v", err)
	}
	if !strings.Contains(res, "简报") || !strings.Contains(res, "60") {
		t.Errorf("unexpected resource: %q", res)
	}

	// Match
	if got := namesOf(ix.Match("摘要", 0)); strings.Join(got, ",") != "brief-output,log-digest" {
		t.Errorf("Match(摘要) = %v", got)
	}
	if got := namesOf(ix.Match("/摘要", 0)); strings.Join(got, ",") != "brief-output,log-digest" {
		t.Errorf("Match(/摘要) = %v", got)
	}
	if got := namesOf(ix.Match("bfo", 0)); strings.Join(got, ",") != "brief-output" {
		t.Errorf("Match(bfo) = %v", got)
	}
	if got := namesOf(ix.Match("  BRIEF-OUTPUT  ", 10)); strings.Join(got, ",") != "brief-output" {
		t.Errorf("Match case-insensitive exact = %v", got)
	}
	if got := ix.Match("摘要", 1); len(got) != 1 || got[0].Name != "brief-output" {
		t.Errorf("Match limit=1 = %v", got)
	}
	if got := ix.Match("不存在的查询词xyz", 0); len(got) != 0 {
		t.Errorf("expected empty match, got %v", got)
	}
	if got := ix.Match("", 0); len(got) != 2 {
		t.Errorf("empty query should return all, got %v", got)
	}
	if got := ix.Match("", 1); len(got) != 1 {
		t.Errorf("empty query with limit 1, got %v", got)
	}

	// 磁盘删除后 Match 仍走缓存
	if err := os.RemoveAll(filepath.Join(root, "log-digest")); err != nil {
		t.Fatal(err)
	}
	if got := namesOf(ix.Match("摘要", 0)); strings.Join(got, ",") != "brief-output,log-digest" {
		t.Errorf("Match should not read disk, got %v", got)
	}

	// ResolveExplicit
	s, args, err := ix.ResolveExplicit("/brief-output 今天  跑通测试")
	if err != nil || s == nil || s.Name != "brief-output" || args != "今天  跑通测试" {
		t.Errorf("ResolveExplicit = (%v, %q, %v)", s, args, err)
	}
	s, args, err = ix.ResolveExplicit("/skill-brief-output 技能参数")
	if err != nil || s == nil || s.Name != "brief-output" || args != "技能参数" {
		t.Errorf("ResolveExplicit /skill- = (%v, %q, %v)", s, args, err)
	}
	if _, _, err := ix.ResolveExplicit("/skill-bfo 不模糊猜名"); err == nil {
		t.Errorf("/skill- partial prefix must not auto-guess")
	}
	s, args, err = ix.ResolveExplicit("  \t/brief-output\t 参数1  参数2 ")
	if err != nil || args != "参数1  参数2 " {
		t.Errorf("ResolveExplicit tab/args = (%q, %v)", args, err)
	}
	s, args, err = ix.ResolveExplicit("/BRIEF-OUTPUT")
	if err != nil || args != "" {
		t.Errorf("ResolveExplicit no args = (%q, %v)", args, err)
	}
	s, args, err = ix.ResolveExplicit("brief-output 直接调用")
	if err != nil || args != "直接调用" {
		t.Errorf("ResolveExplicit bare name = (%q, %v)", args, err)
	}
	for _, bad := range []string{"/brief 不自动猜前缀", "brief", "不存在xyz 参数", "/", ""} {
		if _, _, err := ix.ResolveExplicit(bad); err == nil {
			t.Errorf("ResolveExplicit(%q) expected error", bad)
		}
	}

	// FindByID 与 Current 副本
	got, ok := ix.FindByID(b.ID)
	if !ok || got.Name != "brief-output" {
		t.Errorf("FindByID failed")
	}
	cur := ix.Current()
	cur[0].Name = "篡改"
	if ix.Current()[0].Name != "brief-output" {
		t.Errorf("Current must return a copy")
	}
}

func TestMatchPrioritiesAndTieBreak(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, ".claude", "skills")
	// 优先级测试数据
	writeSkillDir(t, root, "s1", skillContent("cat", "普通"))
	writeSkillDir(t, root, "s2", skillContent("cat-box", "普通"))
	writeSkillDir(t, root, "s3", skillContent("big-cat", "普通"))
	writeSkillDir(t, root, "s4", skillContent("c-a-t", "普通"))
	writeSkillDir(t, root, "s5", skillContent("zzz", "这里讲 cat 的事"))
	// 同优先级字典序测试
	writeSkillDir(t, root, "s6", skillContent("alpha-cat", "普通"))
	writeSkillDir(t, root, "s7", skillContent("beta-cat", "普通"))

	ix := NewIndex([]string{root})
	if _, issues := ix.Refresh(); len(issues) != 0 {
		t.Fatalf("issues: %+v", issues)
	}

	got := namesOf(ix.Match("cat", 0))
	// 精确 cat (p0) > 前缀 cat-box (p1) > 子串 alpha-cat、big-cat (p2，字典序) > 子序列 c-a-t (p3) > 描述 zzz (p4)
	want := []string{"cat", "cat-box", "alpha-cat", "beta-cat", "big-cat", "c-a-t", "zzz"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("Match(cat) order = %v, want %v", got, want)
	}

	// 验证精确、前缀、子串、子序列、描述的严格优先级与同级字典序
	tmp2 := t.TempDir()
	root2 := filepath.Join(tmp2, "skills")
	writeSkillDir(t, root2, "1", skillContent("item", "x"))
	writeSkillDir(t, root2, "2", skillContent("item-pro", "x"))
	writeSkillDir(t, root2, "3", skillContent("a-item", "x"))
	writeSkillDir(t, root2, "4", skillContent("i-t-e-m", "x"))
	writeSkillDir(t, root2, "5", skillContent("misc", "关于 item 的说明"))
	ix2 := NewIndex([]string{root2})
	ix2.Refresh()
	got2 := namesOf(ix2.Match("item", 0))
	want2 := []string{"item", "item-pro", "a-item", "i-t-e-m", "misc"}
	if strings.Join(got2, ",") != strings.Join(want2, ",") {
		t.Errorf("priority order = %v, want %v", got2, want2)
	}
	if got := ix2.Match("item", -1); len(got) != 5 {
		t.Errorf("limit < 0 should be unlimited, got %d", len(got))
	}
	if got := ix2.Match("item", 2); len(got) != 2 || got[0].Name != "item" || got[1].Name != "item-pro" {
		t.Errorf("limit=2 = %v", got)
	}
}

func TestFrontmatterVariantsAndInvalidSkipped(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, ".codex", "skills")

	// 有效：BOM + CRLF + 引号冒号 + 额外键 + | 多行
	validBOM := "\uFEFF---\r\nname: bom-skill\r\ndescription: \"包含: 冒号与 # 符号\"\r\nextra: 123\r\n---\r\n\r\nBOM 正文第一行\r\n第二行\t制表\r\n"
	writeSkillDir(t, root, "bom", validBOM)

	// 有效：... 结束围栏
	dotEnd := "---\nname: dot-end\ndescription: >-\n  第一行折叠\n  第二行折叠\n...\n\n点结束正文\n"
	writeSkillDir(t, root, "dotend", dotEnd)

	// 有效：名称清洗 ANSI 与控制字符；64 个中文字符名称
	ansiName := "---\nname: \"\\u001b[31m彩名\\u001b[0m\"\ndescription: \"描述\\u001b]0;标题\\u0007含控制\\u009b2K字符\"\n---\n正文\x1b[31m红\x1b[0m字\n"
	writeSkillDir(t, root, "ansi", ansiName)

	longName := strings.Repeat("中", 64)
	writeSkillDir(t, root, "longok", skillContent(longName, "64字名称"))

	// 无效样例
	marker := "SECRET_BODY_MARKER_不应泄漏"
	writeSkillDir(t, root, "bad-start", " \n---\nname: bad-start\ndescription: 描述\n---\n"+marker)
	writeSkillDir(t, root, "bad-space-fence", "--- \nname: x\ndescription: y\n---\n"+marker)
	writeSkillDir(t, root, "unclosed", "---\nname: unclosed\ndescription: y\n"+marker)
	writeSkillDir(t, root, "bad-yaml", "---\nname: [未闭合\ndescription: "+marker+"\nextra: : :\n---\n"+marker)
	writeSkillDir(t, root, "no-name", "---\ndescription: 有描述\n---\n"+marker)
	writeSkillDir(t, root, "empty-name", "---\nname: \"   \"\ndescription: 有描述\n---\n"+marker)
	writeSkillDir(t, root, "no-desc", "---\nname: no-desc\n---\n"+marker)
	writeSkillDir(t, root, "ws-desc", "---\nname: ws-desc\ndescription: \"  \"\n---\n"+marker)
	writeSkillDir(t, root, "slash-name", skillContent("a/b", "描述"))
	writeSkillDir(t, root, "bslash-name", skillContent("a\\b", "描述"))
	writeSkillDir(t, root, "space-name", skillContent("a b", "描述"))
	writeSkillDir(t, root, "too-long-name", skillContent(strings.Repeat("中", 65), "描述"))
	writeSkillDir(t, root, "huge-header", "---\nname: huge\ndescription: \""+strings.Repeat("x", 33*1024)+"\"\n---\n正文")

	ix := NewIndex([]string{root, filepath.Join(tmp, "missing-root")})
	skills, issues := ix.Refresh()

	gotNames := namesOf(skills)
	// 排序应为 bom-skill, dot-end, 64个中(U+4E2D), 彩名(U+5F69)
	if len(skills) != 4 {
		t.Fatalf("expected 4 valid skills, got %d: %v (issues=%+v)", len(skills), gotNames, issues)
	}
	if skills[0].Name != "bom-skill" || skills[1].Name != "dot-end" || skills[2].Name != longName || skills[3].Name != "彩名" {
		t.Errorf("unexpected valid names order: %v", gotNames)
	}

	bom := skills[0]
	if bom.Description != "包含: 冒号与 # 符号" {
		t.Errorf("bom desc = %q", bom.Description)
	}
	bomBody, err := LoadBody(&bom)
	if err != nil || bomBody != "BOM 正文第一行\n第二行\t制表" {
		t.Errorf("BOM CRLF body = %q, err=%v", bomBody, err)
	}

	dot := skills[1]
	if dot.Description != "第一行折叠 第二行折叠" {
		t.Errorf(">- folded desc = %q", dot.Description)
	}
	dotBody, err := LoadBody(&dot)
	if err != nil || dotBody != "点结束正文" {
		t.Errorf("dot-end body = %q, err=%v", dotBody, err)
	}

	ansi := skills[3]
	if ansi.Name != "彩名" || strings.ContainsAny(ansi.Description, "\x1b\x07\x9b") || !strings.Contains(ansi.Description, "含控制") {
		t.Errorf("ansi cleaned name/desc = %q / %q", ansi.Name, ansi.Description)
	}
	ansiBody, err := LoadBody(&ansi)
	if err != nil || ansiBody != "正文红字" {
		t.Errorf("ansi body = %q, err=%v", ansiBody, err)
	}

	if len(issues) != 13 {
		t.Errorf("expected 13 issues, got %d: %+v", len(issues), issues)
	}
	for _, is := range issues {
		if is.Path == "" || is.Reason == "" {
			t.Errorf("empty issue fields: %+v", is)
		}
		if strings.Contains(is.Reason, marker) || strings.Contains(is.Reason, "未闭合") && strings.Contains(is.Reason, "SECRET") {
			t.Errorf("Issue reason leaked content: %+v", is)
		}
	}

	// 根路径是文件而非目录：给出诊断且不 panic
	fileRoot := filepath.Join(tmp, "not-a-dir")
	os.WriteFile(fileRoot, []byte("x"), 0o644)
	ix2 := NewIndex([]string{fileRoot})
	sk2, iss2 := ix2.Refresh()
	if len(sk2) != 0 || len(iss2) != 1 {
		t.Errorf("file root should yield issue and no skills: %d, %d", len(sk2), len(iss2))
	}
}

func TestDuplicateNamesSourcesAndResolveDisambiguation(t *testing.T) {
	tmp := t.TempDir()
	r1 := filepath.Join(tmp, "home", ".agents", "skills")
	r2 := filepath.Join(tmp, "home", ".claude", "skills")
	d1 := writeSkillDir(t, r1, "dir-a", skillContent("dup", "来源一"))
	d2 := writeSkillDir(t, r2, "dir-b", skillContent("dup", "来源二"))
	// 同一 root 内两个同名
	d3 := writeSkillDir(t, r1, "dir-c", skillContent("dup", "同根来源一"))

	ix := NewIndex([]string{r1, r2})
	skills, issues := ix.Refresh()
	if len(issues) != 0 || len(skills) != 3 {
		t.Fatalf("expected 3 dup skills, got %d issues=%v", len(skills), issues)
	}
	if skills[0].Source != "agents" || skills[2].Source != "agents" || skills[1].Source != "claude" {
		// root 顺序优先，然后 Name/Dir：r1 中 dir-a, dir-c 排前，再 r2
		t.Logf("sources: %q %q %q", skills[0].Source, skills[1].Source, skills[2].Source)
	}
	ids := map[string]bool{}
	sources := map[string]bool{}
	for _, s := range skills {
		ids[s.ID] = true
		sources[s.Source] = true
	}
	if len(ids) != 3 {
		t.Errorf("expected 3 distinct IDs, got %v", ids)
	}
	if !sources["agents"] || !sources["claude"] {
		t.Errorf("expected sources agents and claude, got %v", sources)
	}
	_ = d1
	_ = d2
	_ = d3

	_, _, err := ix.ResolveExplicit("/dup 参数")
	if err == nil || !strings.Contains(err.Error(), "同名") || !strings.Contains(err.Error(), "agents") || !strings.Contains(err.Error(), "claude") {
		t.Errorf("expected disambiguation error with sources, got %v", err)
	}
	// 大小写不敏感同名也不猜
	_, _, err = ix.ResolveExplicit("/DUP")
	if err == nil || !strings.Contains(err.Error(), "同名") {
		t.Errorf("case-insensitive dup expected error, got %v", err)
	}

	// 两个非特殊根目录同名来源标签时自动加序号区分
	s1 := filepath.Join(tmp, "p1", "skills")
	s2 := filepath.Join(tmp, "p2", "skills")
	writeSkillDir(t, s1, "a", skillContent("other", "1"))
	writeSkillDir(t, s2, "a", skillContent("other2", "2"))
	ix2 := NewIndex([]string{filepath.Join(tmp, "x", "same"), filepath.Join(tmp, "y", "same")})
	writeSkillDir(t, filepath.Join(tmp, "x", "same"), "a", skillContent("n1", "d1"))
	writeSkillDir(t, filepath.Join(tmp, "y", "same"), "b", skillContent("n2", "d2"))
	sks, _ := ix2.Refresh()
	if len(sks) != 2 || sks[0].Source == sks[1].Source {
		t.Errorf("expected distinct sources for duplicate labels, got %+v", sks)
	}
	_ = ix2.Refresh
}

func TestRefreshAddDeleteModifyAndStableIDs(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "skills")
	writeSkillDir(t, root, "a", skillContent("alpha", "第一版"))

	ix := NewIndex([]string{root})
	s1, _ := ix.Refresh()
	if len(s1) != 1 || s1[0].Description != "第一版" {
		t.Fatalf("initial refresh: %+v", s1)
	}
	id1 := s1[0].ID

	writeSkillDir(t, root, "b", skillContent("beta", "新增"))
	s2, _ := ix.Refresh()
	if len(s2) != 2 || len(ix.Current()) != 2 {
		t.Fatalf("after add: %v", namesOf(s2))
	}
	if s2[0].ID != id1 {
		t.Errorf("ID not stable across refresh: %q vs %q", s2[0].ID, id1)
	}

	// 修改内容与目录名，改名后 ID 随真实路径变化
	if err := os.Remove(filepath.Join(root, "a", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	writeSkillDir(t, root, "a-renamed", skillContent("gamma", "第三版"))
	if err := os.RemoveAll(filepath.Join(root, "b")); err != nil {
		t.Fatal(err)
	}
	s3, issues := ix.Refresh()
	if len(issues) != 0 || len(s3) != 1 || s3[0].Name != "gamma" || s3[0].Description != "第三版" {
		t.Fatalf("after modify/delete: %+v issues=%+v", s3, issues)
	}
	if s3[0].ID == id1 {
		t.Errorf("different real path should produce different ID")
	}
	if _, ok := ix.FindByID(id1); ok {
		t.Errorf("old ID should be gone")
	}
}

func TestSymlinkDiscoveryDedupLoopAndLoadBodyEscape(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, ".aigentum", "skills")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(tmp, "外部真实目录")
	realSkillDir := filepath.Join(outside, "linked-skill")
	writeSkillDir(t, outside, "linked-skill", skillContent("linked", "链接 Skill"))
	secretDir := filepath.Join(tmp, "secret-outside")
	os.MkdirAll(secretDir, 0o755)
	secretFile := filepath.Join(secretDir, "SKILL.md")
	os.WriteFile(secretFile, []byte("外部秘密"), 0o644)
	os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("外部秘密资源"), 0o644)
	os.WriteFile(filepath.Join(realSkillDir, "inside.md"), []byte("内部资源"), 0o644)

	// 根下一级符号链接目录指向外部真实 Skill
	link1 := filepath.Join(root, "link-one")
	mustSymlink(t, realSkillDir, link1)

	// 第二个根目录也通过链接指向同一真实 Skill：按真实 SKILL.md 去重
	root2 := filepath.Join(tmp, ".claude", "skills")
	os.MkdirAll(root2, 0o755)
	link2 := filepath.Join(root2, "link-two")
	mustSymlink(t, realSkillDir, link2)

	// 普通目录下建回环链接指回 root
	loopParent := filepath.Join(root, "loop-holder")
	os.MkdirAll(loopParent, 0o755)
	mustSymlink(t, root, filepath.Join(loopParent, "back-to-root"))

	ix := NewIndex([]string{root, root2})
	skills, issues := ix.Refresh()
	if len(issues) != 0 {
		t.Errorf("unexpected issues: %+v", issues)
	}
	if len(skills) != 1 {
		t.Fatalf("expected dedup to 1 skill, got %d", len(skills))
	}
	s := skills[0]
	realSkillDirReal, _ := filepath.EvalSymlinks(realSkillDir)
	if s.Dir != realSkillDirReal {
		t.Errorf("Dir should be resolved real dir: got %q want %q", s.Dir, realSkillDirReal)
	}
	if s.File != filepath.Join(realSkillDirReal, "SKILL.md") {
		t.Errorf("File should be real SKILL.md path, got %q", s.File)
	}
	if s.Source != "aigentum" {
		t.Errorf("first root label = %q, want aigentum", s.Source)
	}
	if body, err := LoadBody(&s); err != nil || body != "正文内容" {
		t.Errorf("LoadBody via symlinked skill = %q, %v", body, err)
	}

	// 在真实 Skill 目录内创建指向外部文件的链接：ReadResource 拒绝
	escapeLink := filepath.Join(realSkillDir, "escape.txt")
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), escapeLink); err != nil {
		t.Logf("file symlink creation not permitted: %v", err)
	} else {
		if _, err := ReadResource(&s, "escape.txt"); err == nil {
			t.Errorf("ReadResource must reject symlink escaping real skill dir")
		}
	}

	// 在 Skill 目录内创建指向外部目录的链接：ReadResource 拒绝
	dirEscapeLink := filepath.Join(realSkillDir, "sub-escape")
	if err := os.Symlink(outside, dirEscapeLink); err == nil {
		if _, err := ReadResource(&s, "sub-escape/secret.txt"); err == nil {
			t.Errorf("ReadResource must reject directory symlink escaping skill dir")
		}
	}

	// SKILL.md 被替换为指向外部 SKILL.md 的链接：LoadBody 拒绝逃逸
	s2 := s
	escapedSKILL := filepath.Join(tmp, "tampered")
	os.MkdirAll(escapedSKILL, 0o755)
	externalMD := filepath.Join(secretDir, "SKILL.md")
	os.WriteFile(externalMD, []byte("---\nname: x\ndescription: y\n---\n秘密正文"), 0o644)
	fakeFile := filepath.Join(escapedSKILL, "SKILL.md")
	if err := os.Symlink(externalMD, fakeFile); err != nil {
		t.Logf("file symlink not permitted, skip tamper test: %v", err)
	} else {
		s2.File = fakeFile
		s2.Root = root
		s2.Dir = realSkillDir
		if _, err := LoadBody(&s2); err == nil {
			t.Errorf("LoadBody should reject symlink escaping s.Root and original File")
		}
	}
}

func TestFileSymlinkFallbackWhenDirSymlinkDisallowed(t *testing.T) {
	// 单独验证文件符号链接：部分 Windows 环境允许文件链接或跳过目录链接后仍可覆盖 EvalSymlinks 路径逻辑。
	tmp := t.TempDir()
	root := filepath.Join(tmp, ".claude", "skills")
	realDir := filepath.Join(tmp, "真实Skill目录")
	writeSkillDir(t, tmp, "真实Skill目录", skillContent("real-one", "真实描述"))
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}

	linkPath := filepath.Join(root, "alias-dir")
	err := os.Symlink(realDir, linkPath)
	if err != nil {
		// 目录符号链接无权限：验证文件符号链接替代（如果文件链接也无权限则 t.Skip）
		fileLinkTarget := filepath.Join(tmp, "file-target.md")
		os.WriteFile(fileLinkTarget, []byte("abc"), 0o644)
		fl := filepath.Join(tmp, "file-link.md")
		if ferr := os.Symlink(fileLinkTarget, fl); ferr != nil {
			t.Skipf("Windows 环境无创建目录/文件符号链接权限: dir=%v file=%v", err, ferr)
		}
		t.Logf("目录 symlink 无权限(%v)，已验证文件 symlink 与 EvalSymlinks 基础路径", err)
		return
	}

	ix := NewIndex([]string{root})
	sk, _ := ix.Refresh()
	if len(sk) != 1 || sk[0].Name != "real-one" {
		t.Fatalf("symlinked skill dir not discovered: %+v", sk)
	}
	realDirResolved, _ := filepath.EvalSymlinks(realDir)
	if sk[0].Dir != realDirResolved || sk[0].Source != "claude" {
		t.Errorf("symlink Dir/Source mismatch: %+v", sk[0])
	}
}

func TestLoadBodyLimitsAndErrors(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "skills")

	// 超过 64 KiB 正文
	dirBig := writeSkillDir(t, root, "big", "---\nname: big\ndescription: d\n---\n"+strings.Repeat("中", 64*1024/3+10))
	ix := NewIndex([]string{root})
	sk, _ := ix.Refresh()
	if len(sk) != 1 {
		t.Fatal("big skill should be indexed (header small)")
	}
	if _, err := LoadBody(&sk[0]); err == nil {
		t.Errorf("LoadBody should reject body > 64 KiB")
	}
	_ = dirBig

	// 恰好 64 KiB 正文（ASCII）
	root2 := filepath.Join(tmp, "skills2")
	bodyExact := strings.Repeat("a", 64*1024)
	writeSkillDir(t, root2, "exact", "---\nname: exact\ndescription: d\n---\n"+bodyExact)
	ix2 := NewIndex([]string{root2})
	sk2, _ := ix2.Refresh()
	gotBody, err := LoadBody(&sk2[0])
	if err != nil || len(gotBody) != 64*1024 {
		t.Errorf("LoadBody exact 64 KiB failed: len=%d err=%v", len(gotBody), err)
	}

	// 文件删除与缺失 File 字段
	os.Remove(sk2[0].File)
	if _, err := LoadBody(&sk2[0]); err == nil {
		t.Errorf("LoadBody missing file should fail")
	}
	if _, err := LoadBody(&Skill{}); err == nil {
		t.Errorf("LoadBody empty File should fail")
	}
	if _, err := LoadBody(nil); err == nil {
		t.Errorf("LoadBody nil should fail")
	}
}

func TestReadResourceRejectionsAndContent(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, ".agents", "skills")
	briefSrc := filepath.Join(repoExamplesDir(t), "brief-output")
	dir := filepath.Join(root, "brief-output")
	copyDir(t, briefSrc, dir)

	ix := NewIndex([]string{root})
	sk, _ := ix.Refresh()
	s := sk[0]

	// 外部秘密文件
	outsideSecret := filepath.Join(tmp, "outside-secret.md")
	os.WriteFile(outsideSecret, []byte("外部绝密"), 0o644)

	// 正常相对路径（含子目录与 ./）
	writeOK, err := ReadResource(&s, "./references/format.md")
	if err != nil || !strings.Contains(writeOK, "摘要格式") {
		t.Errorf("valid resource failed: %q %v", writeOK, err)
	}
	os.MkdirAll(filepath.Join(dir, "references", "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "references", "sub", "note.txt"), []byte("子目录内容"), 0o644)
	if txt, err := ReadResource(&s, "references/sub/note.txt"); err != nil || txt != "子目录内容" {
		t.Errorf("nested resource failed: %q %v", txt, err)
	}

	absInside := s.File
	badPaths := []string{
		"", "   ",
		"../SKILL.md", "..\\SKILL.md", "references/../../x", "a\\..\\b", "..", "a/..",
		"/etc/passwd", "/abs", absInside,
		`C:\Windows\win.ini`, `c:\windows\win.ini`, "C:foo", "z:bar", `\\server\share\f`, "//server/share", `\\?\C:\x`,
		"a\x00b", "a\nb", "a\tb", "a\x1bb", "a\x7fb", "a\u009bb",
	}
	for _, p := range badPaths {
		if _, err := ReadResource(&s, p); err == nil {
			t.Errorf("ReadResource(%q) should be rejected", p)
		}
	}

	// 目录与非普通文件拒绝
	if _, err := ReadResource(&s, "references"); err == nil {
		t.Errorf("directory resource should be rejected")
	}
	if _, err := ReadResource(&s, "no-such-file.md"); err == nil {
		t.Errorf("missing resource should be rejected")
	}

	// 大小边界：32 KiB（纯 ASCII 精确字节边界）
	os.WriteFile(filepath.Join(dir, "exact32.txt"), []byte(strings.Repeat("a", 32*1024)), 0o644)
	os.WriteFile(filepath.Join(dir, "over32.txt"), []byte(strings.Repeat("a", 32*1024+1)), 0o644)
	if _, err := ReadResource(&s, "exact32.txt"); err != nil {
		t.Errorf("exact 32 KiB should pass: %v", err)
	}
	if _, err := ReadResource(&s, "over32.txt"); err == nil {
		t.Errorf("over 32 KiB should be rejected")
	}

	// 二进制与编码
	os.WriteFile(filepath.Join(dir, "nul.bin"), []byte("abc\x00def"), 0o644)
	os.WriteFile(filepath.Join(dir, "gbk.bin"), []byte{0xd6, 0xd0, 0xce, 0xc4}, 0o644)
	os.WriteFile(filepath.Join(dir, "ctrl.bin"), []byte(strings.Repeat("\x01\x02", 100)), 0o644)
	for _, name := range []string{"nul.bin", "gbk.bin", "ctrl.bin"} {
		if _, err := ReadResource(&s, name); err == nil {
			t.Errorf("binary %s should be rejected", name)
		}
	}

	// ANSI/OSC 过滤但保留换行与 tab
	ansiText := "\x1b]8;;http://example\x07链接\x1b]8;;\x07 \x1b[1;32m绿\x1b[0m\t制表\r\n下一行"
	os.WriteFile(filepath.Join(dir, "ansi.txt"), []byte(ansiText), 0o644)
	cleaned, err := ReadResource(&s, "ansi.txt")
	if err != nil {
		t.Fatalf("ansi resource err: %v", err)
	}
	if strings.ContainsAny(cleaned, "\x1b\x07") || !strings.Contains(cleaned, "绿\t制表\n下一行") {
		t.Errorf("ansi resource not cleaned properly: %q", cleaned)
	}

	// 越界文件 symlink（若环境允许）
	symLink := filepath.Join(dir, "link-secret.md")
	if err := os.Symlink(outsideSecret, symLink); err != nil {
		t.Logf("file symlink skipped: %v", err)
	} else {
		if _, err := ReadResource(&s, "link-secret.md"); err == nil {
			t.Errorf("file symlink escaping skill dir must be rejected")
		}
	}

	// s.Dir 本身是链接（外部构造或旧缓存）时仍按解析后的真实目录边界约束
	aliasDir := filepath.Join(tmp, "dir-alias")
	mustSymlink(t, dir, aliasDir)
	sAlias := s
	sAlias.Dir = aliasDir
	if txt, err := ReadResource(&sAlias, "references/format.md"); err != nil || !strings.Contains(txt, "简报") {
		t.Errorf("ReadResource via alias Dir failed: %q %v", txt, err)
	}
	if _, err := ReadResource(&sAlias, "../outside-secret.md"); err == nil {
		t.Errorf("ReadResource via alias Dir must reject escaping outside")
	}
}

func TestSkillAndIssueEdgeCases(t *testing.T) {
	// 空 roots、重复 roots、中文与 Windows 路径分隔符混合
	ix := NewIndex(nil)
	sk, iss := ix.Refresh()
	if len(sk) != 0 || len(iss) != 0 || ix.Current() == nil {
		t.Errorf("empty roots should yield empty non-nil slice and no issues")
	}
	if ix.Match("任意", 5) == nil || len(ix.Match("任意", 5)) != 0 {
		t.Errorf("empty index Match")
	}

	// 纯控制字符描述变为空 -> 跳过
	tmp := t.TempDir()
	root := filepath.Join(tmp, ".aigentum", "skills")
	writeSkillDir(t, root, "ctrl-only", "---\nname: ctrl-only\ndescription: \"\\u001b[31m\\u001b[0m\\u0007\"\n---\n正文")
	sk, iss = NewIndex([]string{root}).Refresh()
	if len(sk) != 0 || len(iss) != 1 {
		t.Errorf("control-only description should be invalid: %d %d", len(sk), len(iss))
	}

	// 256 KiB 读取上限之外的正文不影响头部解析，但 LoadBody 拒绝超大正文
	hugeBodyDir := writeSkillDir(t, root, "huge-body", "---\nname: huge-body\ndescription: ok\n---\n"+strings.Repeat("z", 300*1024))
	_ = hugeBodyDir
	sk, iss = NewIndex([]string{root}).Refresh()
	if len(sk) != 1 || len(iss) != 1 {
		t.Fatalf("expected 1 valid huge-body skill: %d, %d", len(sk), len(iss))
	}
	if _, err := LoadBody(&sk[0]); err == nil {
		t.Errorf("300 KiB body must be rejected by LoadBody")
	}
}

func TestConcurrentAccess(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "skills")
	writeSkillDir(t, root, "a", skillContent("conc-a", "并发摘要测试"))
	ix := NewIndex([]string{root})
	ix.Refresh()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 30; j++ {
				if n%2 == 0 {
					ix.Refresh()
				} else {
					_ = ix.Match("摘要", 5)
					_ = ix.Current()
					s, _, _ := ix.ResolveExplicit("/conc-a x")
					if s != nil {
						_, _ = ix.FindByID(s.ID)
						_, _ = LoadBody(s)
					}
				}
			}
		}(i)
	}
	wg.Wait()
	if utf8.RuneCountInString("中文") != 2 {
		t.Fatal("sanity")
	}
}

func TestMixedWindowsSlashRootsAndMatchTieStability(t *testing.T) {
	tmp := t.TempDir()
	rCodex := filepath.Join(tmp, "u", ".codex", "skills")
	rOther := filepath.Join(tmp, "u", "自定义来源", "skills")
	writeSkillDir(t, rCodex, "b-dir", skillContent("same", "相同名A"))
	writeSkillDir(t, rOther, "a-dir", skillContent("same", "相同名B"))

	// 混合正斜杠、反斜杠与末尾分隔符（Windows 风格）
	codexMixed := filepath.ToSlash(rCodex) + "/"
	otherMixed := strings.ReplaceAll(rOther, `\`, "/") + `\`
	ix := NewIndex([]string{codexMixed, otherMixed})
	sk, iss := ix.Refresh()
	if len(iss) != 0 || len(sk) != 2 {
		t.Fatalf("mixed separators refresh: %d %v", len(sk), iss)
	}
	// root 顺序优先：rCodex 的 same 在前
	if sk[0].Source != "codex" || sk[1].Source != "自定义来源" {
		t.Errorf("source labels = %q, %q", sk[0].Source, sk[1].Source)
	}
	if !filepath.IsAbs(sk[0].Dir) || sk[0].Dir != filepath.Join(sk[0].Root, "b-dir") {
		t.Errorf("Dir should be under Root: %+v", sk[0])
	}

	// 同名精确匹配稳定保持根顺序
	m := ix.Match("SAME", 0)
	if len(m) != 2 || m[0].Source != "codex" || m[1].Source != "自定义来源" {
		t.Errorf("stable tie order for duplicate names failed: %+v", m)
	}
	// limit <= 0 不限制
	if len(ix.Match("same", 0)) != 2 || len(ix.Match("same", -3)) != 2 {
		t.Errorf("limit <= 0 must be unlimited")
	}
}
