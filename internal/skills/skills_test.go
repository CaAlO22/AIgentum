package skills

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDiscoverProjectSkills(t *testing.T) {
	work := t.TempDir()
	dir := filepath.Join(work, ".aigentum", "skills", "code-review")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "---\nname: code-review\ndescription: Review code diffs for quality issues\n---\n\n# Code Review\n\nSteps...\n"
	if err := os.WriteFile(filepath.Join(dir, SkillFileName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	// 无 frontmatter 的技能：回退目录名
	dir2 := filepath.Join(work, ".aigentum", "skills", "plain")
	if err := os.MkdirAll(dir2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir2, SkillFileName), []byte("# No frontmatter\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 无 SKILL.md 的目录应被忽略
	if err := os.MkdirAll(filepath.Join(work, ".aigentum", "skills", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}

	found := Discover(work)
	var cr, plain *Skill
	for i := range found {
		switch found[i].Name {
		case "code-review":
			cr = &found[i]
		case "plain":
			plain = &found[i]
		}
	}
	if cr == nil {
		t.Fatal("code-review skill not discovered")
	}
	if cr.Description != "Review code diffs for quality issues" {
		t.Fatalf("description mismatch: %q", cr.Description)
	}
	if plain == nil {
		t.Fatal("plain skill (no frontmatter) not discovered")
	}
	for _, sk := range found {
		if sk.Name == "empty" {
			t.Fatal("directory without SKILL.md should be ignored")
		}
	}
}

func TestParseFrontmatter(t *testing.T) {
	name, desc := parseFrontmatter("---\nname: \"my-skill\"\ndescription: 'does things'\n---\nbody")
	if name != "my-skill" || desc != "does things" {
		t.Fatalf("got name=%q desc=%q", name, desc)
	}
	name, desc = parseFrontmatter("no frontmatter here")
	if name != "" || desc != "" {
		t.Fatalf("expected empty, got name=%q desc=%q", name, desc)
	}
}
