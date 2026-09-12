// Package skills 实现技能（Skill）发现：扫描技能目录下的 <name>/SKILL.md，
// 解析 YAML frontmatter 中的 name/description，供 system prompt 做渐进式披露
// （agent 仅在任务匹配时通过 read_file 加载 SKILL.md 全文）。
//
// 扫描位置（后者优先去重）：
//   - <工作目录>/.aigentum/skills/
//   - ~/.config/aigentum/skills/
package skills

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// SkillFileName 技能定义文件名。
const SkillFileName = "SKILL.md"

// maxFrontmatterLines frontmatter 解析上限行数。
const maxFrontmatterLines = 50

// Skill 一个已发现的技能。
type Skill struct {
	Name        string `json:"name"`        // frontmatter name，缺省用目录名
	Description string `json:"description"` // frontmatter description
	Path        string `json:"path"`        // SKILL.md 绝对路径
}

// Discover 扫描项目级与用户级技能目录，返回按名称排序的技能列表。
// workDir 为空时仅扫描用户级目录。
func Discover(workDir string) []Skill {
	var dirs []string
	if workDir != "" {
		dirs = append(dirs, filepath.Join(workDir, ".aigentum", "skills"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".config", "aigentum", "skills"))
	}

	found := map[string]Skill{}
	for _, dir := range dirs {
		for _, sk := range scanDir(dir) {
			found[sk.Name] = sk // 同名后者（用户级）覆盖
		}
	}
	out := make([]Skill, 0, len(found))
	for _, sk := range found {
		out = append(out, sk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// scanDir 扫描单个技能根目录：每个含 SKILL.md 的子目录即一个技能。
func scanDir(root string) []Skill {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []Skill
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		path := filepath.Join(root, e.Name(), SkillFileName)
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		name, desc := parseFrontmatter(string(data))
		if name == "" {
			name = e.Name()
		}
		out = append(out, Skill{Name: name, Description: desc, Path: path})
	}
	return out
}

// parseFrontmatter 解析 SKILL.md 顶部的 --- 围栏 YAML frontmatter，
// 仅提取 name 与 description 两个字段（单行值）。
func parseFrontmatter(content string) (name, description string) {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(content, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return "", ""
	}
	for i := 1; i < len(lines) && i <= maxFrontmatterLines; i++ {
		line := strings.TrimSpace(lines[i])
		if line == "---" {
			break
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.Trim(strings.TrimSpace(value), `"'`)
		switch strings.TrimSpace(key) {
		case "name":
			name = value
		case "description":
			description = value
		}
	}
	return name, description
}
