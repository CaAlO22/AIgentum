// Package skills 实现全局 Skill 的发现、内存索引、匹配与受控资源读取。
package skills

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const (
	maxSkillReadBytes = 256 * 1024
	maxHeaderBytes    = 32 * 1024
	maxBodyBytes      = 64 * 1024
	maxResourceBytes  = 32 * 1024
	maxSkillDepth     = 4
	maxNameRunes      = 64
)

// Skill 描述一个已发现的 Skill。Root、Dir、File 均为解析符号链接后的真实路径。
type Skill struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Source      string `json:"source"`
	Root        string `json:"root"`
	Dir         string `json:"dir"`
	File        string `json:"file"`
}

// Issue 描述单个 Skill 或目录的跳过原因，不包含 Skill 正文。
type Issue struct {
	Path   string
	Reason string
}

// Index 缓存当前发现的 Skill 列表，Refresh 之外的查询只读内存。
type Index struct {
	mu     sync.RWMutex
	roots  []string
	skills []Skill
}

type rootInfo struct {
	abs   string
	real  string
	label string
}

type foundItem struct {
	skill   Skill
	rootIdx int
}

// NewIndex 创建一个以给定目录为根（可含空根）的 Skill 索引。
func NewIndex(roots []string) *Index {
	copied := make([]string, 0, len(roots))
	for _, r := range roots {
		if strings.TrimSpace(r) != "" {
			copied = append(copied, r)
		}
	}
	return &Index{roots: copied}
}

// Current 返回当前缓存 Skill 的副本。
func (ix *Index) Current() []Skill {
	if ix == nil {
		return []Skill{}
	}
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	out := make([]Skill, len(ix.skills))
	copy(out, ix.skills)
	return out
}

// FindByID 按 ID 在当前缓存中查找 Skill。
func (ix *Index) FindByID(id string) (*Skill, bool) {
	if ix == nil {
		return nil, false
	}
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	for _, s := range ix.skills {
		if s.ID == id {
			copied := s
			return &copied, true
		}
	}
	return nil, false
}

// Refresh 重新扫描所有根目录并更新缓存。
func (ix *Index) Refresh() ([]Skill, []Issue) {
	if ix == nil {
		return []Skill{}, nil
	}
	var items []foundItem
	var issues []Issue
	seenFiles := make(map[string]bool)

	infos := make([]rootInfo, 0, len(ix.roots))
	for _, r := range ix.roots {
		abs, err := filepath.Abs(r)
		if err != nil {
			issues = append(issues, Issue{Path: r, Reason: "根目录路径无效"})
			continue
		}
		abs = cleanRealPath(abs)
		st, err := os.Stat(abs)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				issues = append(issues, Issue{Path: abs, Reason: "无法访问根目录或权限不足"})
			}
			continue
		}
		if !st.IsDir() {
			issues = append(issues, Issue{Path: abs, Reason: "根路径不是目录"})
			continue
		}
		realDirRaw, err := filepath.EvalSymlinks(abs)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				issues = append(issues, Issue{Path: abs, Reason: "无法解析根目录路径或权限不足"})
			}
			continue
		}
		infos = append(infos, rootInfo{abs: abs, real: cleanRealPath(realDirRaw), label: sourceLabel(abs)})
	}

	usedLabels := make(map[string]bool)
	for i := range infos {
		base := infos[i].label
		label := base
		for n := 2; usedLabels[label]; n++ {
			label = fmt.Sprintf("%s-%d", base, n)
		}
		usedLabels[label] = true
		infos[i].label = label
	}

	for rootIdx, info := range infos {
		visitedDirs := map[string]bool{pathKey(info.real): true}
		ix.scanDir(info, info.real, 1, rootIdx, visitedDirs, seenFiles, &items, &issues)
	}

	sort.SliceStable(items, func(i, j int) bool {
		if items[i].rootIdx != items[j].rootIdx {
			return items[i].rootIdx < items[j].rootIdx
		}
		if items[i].skill.Name != items[j].skill.Name {
			return items[i].skill.Name < items[j].skill.Name
		}
		return items[i].skill.Dir < items[j].skill.Dir
	})

	out := make([]Skill, len(items))
	for i, it := range items {
		out[i] = it.skill
	}
	issuesCopy := make([]Issue, len(issues))
	copy(issuesCopy, issues)

	ix.mu.Lock()
	ix.skills = out
	ix.mu.Unlock()

	return out, issuesCopy
}

// scanDir 在有限深度内扫描目录的子项；带 SKILL.md 的目录视为 Skill 目录并不再深入。
func (ix *Index) scanDir(info rootInfo, dir string, depth, rootIdx int, visited map[string]bool, seenFiles map[string]bool, items *[]foundItem, issues *[]Issue) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if depth == 1 || !errors.Is(err, fs.ErrNotExist) {
			*issues = append(*issues, Issue{Path: dir, Reason: "读取目录失败或权限不足"})
		}
		return
	}

	for _, entry := range entries {
		full := filepath.Join(dir, entry.Name())
		st, err := os.Stat(full) // 跟随符号链接
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue // 失效链接或普通文件跳过
			}
			if entry.IsDir() || entry.Type()&fs.ModeSymlink != 0 {
				*issues = append(*issues, Issue{Path: full, Reason: "无法访问子目录或权限不足"})
			}
			continue
		}
		if !st.IsDir() {
			continue
		}
		realDirRaw, err := filepath.EvalSymlinks(full)
		if err != nil {
			*issues = append(*issues, Issue{Path: full, Reason: "无法解析目录链接或权限不足"})
			continue
		}
		realDir := cleanRealPath(realDirRaw)
		key := pathKey(realDir)
		if visited[key] {
			continue // 防止目录链接环及同一真实目录重复扫描
		}
		visited[key] = true

		skillFile := filepath.Join(realDir, "SKILL.md")
		sfStat, sfErr := os.Stat(skillFile)
		if sfErr == nil {
			if !sfStat.Mode().IsRegular() {
				*issues = append(*issues, Issue{Path: skillFile, Reason: "SKILL.md 不是普通文件"})
				continue
			}
			s, issue, ok := loadSkillMeta(skillFile, info.real, realDir, info.label)
			if !ok {
				*issues = append(*issues, issue)
				continue
			}
			idKey := pathKey(s.File)
			if realFileRaw, err := filepath.EvalSymlinks(s.File); err == nil {
				idKey = pathKey(cleanRealPath(realFileRaw))
			}
			if seenFiles[idKey] {
				continue
			}
			seenFiles[idKey] = true
			*items = append(*items, foundItem{skill: s, rootIdx: rootIdx})
			continue
		}
		if !errors.Is(sfErr, fs.ErrNotExist) {
			*issues = append(*issues, Issue{Path: skillFile, Reason: "无法访问 SKILL.md 或权限不足"})
			continue
		}

		if depth < maxSkillDepth {
			ix.scanDir(info, realDir, depth+1, rootIdx, visited, seenFiles, items, issues)
		}
	}
}

func loadSkillMeta(filePath, rootReal, dirReal, source string) (Skill, Issue, bool) {
	fileRealRaw, err := filepath.EvalSymlinks(filePath)
	if err != nil {
		return Skill{}, Issue{Path: filePath, Reason: "无法解析 SKILL.md 路径或文件已删除"}, false
	}
	fileReal := cleanRealPath(fileRealRaw)
	f, err := os.Open(fileReal)
	if err != nil {
		return Skill{}, Issue{Path: filePath, Reason: "读取 SKILL.md 失败或权限不足"}, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return Skill{}, Issue{Path: filePath, Reason: "SKILL.md 不是普通文件或无法读取"}, false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSkillReadBytes))
	if err != nil {
		return Skill{}, Issue{Path: filePath, Reason: "读取 SKILL.md 失败或权限不足"}, false
	}

	header, _, ferr := splitFrontmatter(data)
	if ferr != nil {
		return Skill{}, Issue{Path: filePath, Reason: ferr.Error()}, false
	}

	var fm struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}
	if err := yaml.Unmarshal(header, &fm); err != nil {
		return Skill{}, Issue{Path: filePath, Reason: "YAML frontmatter 解析错误（语法无效）"}, false
	}

	rawName := strings.TrimSpace(fm.Name)
	if rawName == "" {
		return Skill{}, Issue{Path: filePath, Reason: "缺少有效的 name 名称"}, false
	}
	name := cleanText(rawName, false)
	if name == "" {
		return Skill{}, Issue{Path: filePath, Reason: "缺少有效的 name 名称"}, false
	}
	if !validSkillName(name) {
		return Skill{}, Issue{Path: filePath, Reason: "name 名称无效：含空白、路径分隔符或超过 64 字符"}, false
	}

	rawDesc := strings.TrimSpace(fm.Description)
	if rawDesc == "" {
		return Skill{}, Issue{Path: filePath, Reason: "缺少有效的 description 描述"}, false
	}
	desc := cleanText(rawDesc, false)
	if desc == "" {
		return Skill{}, Issue{Path: filePath, Reason: "缺少有效的 description 描述"}, false
	}

	return Skill{
		ID:          computeID(fileReal),
		Name:        name,
		Description: desc,
		Source:      cleanText(source, false),
		Root:        rootReal,
		Dir:         dirReal,
		File:        fileReal,
	}, Issue{}, true
}

func computeID(realFile string) string {
	sum := sha256.Sum256([]byte(cleanRealPath(realFile)))
	return hex.EncodeToString(sum[:12])
}

func validSkillName(name string) bool {
	if name == "" || utf8.RuneCountInString(name) > maxNameRunes {
		return false
	}
	for _, r := range name {
		if r == '/' || r == '\\' || unicode.IsSpace(r) || isControlRune(r) {
			return false
		}
	}
	return true
}

// Match 在当前缓存中进行纯内存匹配，不访问磁盘。
func (ix *Index) Match(query string, limit int) []Skill {
	if ix == nil {
		return []Skill{}
	}
	q := strings.TrimSpace(query)
	q = strings.TrimPrefix(q, "/")
	q = strings.TrimSpace(q)
	q = strings.ToLower(q)

	ix.mu.RLock()
	snapshot := make([]Skill, len(ix.skills))
	copy(snapshot, ix.skills)
	ix.mu.RUnlock()

	if q == "" {
		if limit > 0 && len(snapshot) > limit {
			snapshot = snapshot[:limit]
		}
		return snapshot
	}

	type scored struct {
		s  Skill
		rk int
	}
	scoredList := make([]scored, 0, len(snapshot))
	for _, s := range snapshot {
		nameLower := strings.ToLower(s.Name)
		descLower := strings.ToLower(s.Description)
		p := -1
		switch {
		case nameLower == q:
			p = 0
		case strings.HasPrefix(nameLower, q):
			p = 1
		case strings.Contains(nameLower, q):
			p = 2
		case isSubsequence(q, nameLower):
			p = 3
		case strings.Contains(descLower, q):
			p = 4
		}
		if p >= 0 {
			scoredList = append(scoredList, scored{s: s, rk: p})
		}
	}

	sort.SliceStable(scoredList, func(i, j int) bool {
		if scoredList[i].rk != scoredList[j].rk {
			return scoredList[i].rk < scoredList[j].rk
		}
		if scoredList[i].s.Name != scoredList[j].s.Name {
			return scoredList[i].s.Name < scoredList[j].s.Name
		}
		return false
	})

	out := make([]Skill, len(scoredList))
	for i, sc := range scoredList {
		out[i] = sc.s
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func isSubsequence(needle, hay string) bool {
	nr := []rune(needle)
	hr := []rune(hay)
	j := 0
	for i := 0; i < len(hr) && j < len(nr); i++ {
		if hr[i] == nr[j] {
			j++
		}
	}
	return j == len(nr)
}

// ResolveExplicit 解析形如 "/skill-name 参数..."（或兼容的 "/name 参数..."）以及不带 "/" 的首 token 精确名称调用。
func (ix *Index) ResolveExplicit(input string) (skill *Skill, args string, err error) {
	s := strings.TrimLeftFunc(input, unicode.IsSpace)
	if strings.HasPrefix(s, "/skill-") {
		s = strings.TrimLeft(s[len("/skill-"):], " \t")
	} else if strings.HasPrefix(s, "/") {
		s = strings.TrimLeft(s[1:], " \t")
	}
	if s == "" {
		return nil, "", errors.New("未指定 Skill 名称")
	}

	tokenEnd := strings.IndexFunc(s, unicode.IsSpace)
	var token, rest string
	if tokenEnd < 0 {
		token, rest = s, ""
	} else {
		token, rest = s[:tokenEnd], s[tokenEnd:]
	}
	argText := strings.TrimLeft(rest, " \t")

	if ix == nil {
		return nil, "", errors.New("Skill 索引未初始化")
	}
	ix.mu.RLock()
	matches := make([]Skill, 0, 2)
	for _, sk := range ix.skills {
		if strings.EqualFold(sk.Name, token) {
			matches = append(matches, sk)
		}
	}
	ix.mu.RUnlock()

	switch len(matches) {
	case 0:
		return nil, "", fmt.Errorf("未找到名为 %q 的 Skill，未执行任何近似匹配", cleanText(token, false))
	case 1:
		sk := matches[0]
		return &sk, argText, nil
	default:
		counts := make(map[string]int)
		for _, m := range matches {
			counts[m.Source]++
		}
		seenHint := make(map[string]bool)
		hints := make([]string, 0, len(matches))
		for _, m := range matches {
			src := m.Source
			if src == "" {
				src = filepath.Base(m.Dir)
			}
			if counts[m.Source] > 1 {
				src = src + "(" + filepath.Base(m.Dir) + ")"
			}
			if !seenHint[src] {
				seenHint[src] = true
				hints = append(hints, src)
			}
		}
		return nil, "", fmt.Errorf("存在 %d 个同名 Skill %q，请按来源消歧后选择（来源：%s）", len(matches), cleanText(token, false), strings.Join(hints, "、"))
	}
}

// LoadBody 读取 Skill 正文（frontmatter 之后部分），校验路径与大小并清理控制序列。
func LoadBody(s *Skill) (string, error) {
	if s == nil || strings.TrimSpace(s.File) == "" {
		return "", errors.New("Skill 路径为空")
	}
	realFileRaw, err := filepath.EvalSymlinks(s.File)
	if err != nil {
		return "", errors.New("SKILL.md 不存在、符号链接失效或无法解析")
	}
	realFile := cleanRealPath(realFileRaw)
	if !strings.EqualFold(filepath.Base(realFile), "SKILL.md") {
		return "", errors.New("目标不是 SKILL.md 文件")
	}

	sDirReal := cleanRealPath(s.Dir)
	if d, err := filepath.EvalSymlinks(s.Dir); err == nil {
		sDirReal = cleanRealPath(d)
	}
	sRootReal := cleanRealPath(s.Root)
	if r, err := filepath.EvalSymlinks(s.Root); err == nil {
		sRootReal = cleanRealPath(r)
	}

	origClean := cleanRealPath(s.File)
	if !samePath(realFile, origClean) && !withinDir(sRootReal, realFile) && !withinDir(sDirReal, realFile) {
		return "", errors.New("SKILL.md 真实路径越出允许的目录范围")
	}

	f, err := os.Open(realFile)
	if err != nil {
		return "", errors.New("读取 SKILL.md 失败或权限不足")
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return "", errors.New("SKILL.md 不是普通文件")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSkillReadBytes+1))
	if err != nil {
		return "", errors.New("读取 SKILL.md 失败")
	}
	_, body, ferr := splitFrontmatter(data)
	if ferr != nil {
		return "", ferr
	}
	if len(body) > maxBodyBytes {
		return "", errors.New("Skill 正文超过 64 KiB 上限")
	}
	return strings.TrimSpace(cleanText(string(body), true)), nil
}

// ReadResource 读取 Skill 目录内的相对文本资源，严格防止路径逃逸与二进制读取。
func ReadResource(s *Skill, relPath string) (string, error) {
	if s == nil {
		return "", errors.New("Skill 为空")
	}
	if err := validateRelPath(relPath); err != nil {
		return "", err
	}

	dirRealRaw, err := filepath.EvalSymlinks(s.Dir)
	if err != nil {
		return "", errors.New("Skill 目录不存在或无法解析")
	}
	dirReal := cleanRealPath(dirRealRaw)

	full := filepath.Join(dirReal, filepath.FromSlash(relPath))
	if !withinDir(dirReal, full) || samePath(dirReal, full) {
		return "", errors.New("资源路径越界")
	}
	targetRealRaw, err := filepath.EvalSymlinks(full)
	if err != nil {
		return "", errors.New("资源不存在、链接失效或无法解析")
	}
	targetReal := cleanRealPath(targetRealRaw)
	if !withinDir(dirReal, targetReal) || samePath(dirReal, targetReal) {
		return "", errors.New("资源真实路径越出 Skill 目录")
	}

	f, err := os.Open(targetReal)
	if err != nil {
		return "", errors.New("读取资源失败或权限不足")
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return "", errors.New("资源不是普通文件")
	}
	if st.Size() > maxResourceBytes {
		return "", errors.New("资源超过 32 KiB 上限")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxResourceBytes+1))
	if err != nil {
		return "", errors.New("读取资源失败")
	}
	if len(data) > maxResourceBytes {
		return "", errors.New("资源超过 32 KiB 上限")
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return "", errors.New("资源包含 NUL 字节，疑似二进制文件")
	}
	if !utf8.Valid(data) {
		return "", errors.New("资源不是有效的 UTF-8 文本")
	}

	withoutANSI := stripANSISequences(string(data))
	runes := []rune(withoutANSI)
	ctrl := 0
	for _, r := range runes {
		if isControlRune(r) && r != '\n' && r != '\t' && r != '\r' {
			ctrl++
		}
	}
	if ctrl > 0 && (ctrl*20 > len(runes) || ctrl > 32) {
		return "", errors.New("资源包含过多控制字符，疑似二进制文件")
	}

	return cleanText(withoutANSI, true), nil
}

func validateRelPath(rel string) error {
	if rel == "" || strings.TrimSpace(rel) == "" {
		return errors.New("资源路径为空")
	}
	for _, r := range rel {
		if r == 0 || isControlRune(r) {
			return errors.New("资源路径包含控制字符或 NUL")
		}
	}
	if strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) {
		return errors.New("拒绝绝对路径或 UNC 路径")
	}
	if filepath.IsAbs(rel) || filepath.VolumeName(rel) != "" || strings.Contains(rel, ":") {
		return errors.New("拒绝绝对路径或带盘符路径")
	}
	segs := strings.FieldsFunc(rel, func(r rune) bool { return r == '/' || r == '\\' })
	for _, seg := range segs {
		if seg == ".." {
			return errors.New("拒绝包含 .. 的越界路径")
		}
	}
	cleaned := filepath.ToSlash(filepath.Clean(rel))
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return errors.New("拒绝越界路径")
	}
	return nil
}

var (
	errFrontmatterStart  = errors.New("缺少 YAML frontmatter 起始围栏 ---")
	errFrontmatterEnd    = errors.New("YAML frontmatter 未闭合或缺少结束围栏")
	errFrontmatterTooBig = errors.New("YAML frontmatter 超过 32 KiB 上限")
)

// splitFrontmatter 解析 YAML 围栏并返回 YAML 文本与正文原始字节。
func splitFrontmatter(data []byte) (header []byte, body []byte, err error) {
	b := data
	if bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}) {
		b = b[3:]
	}
	pos := 0
	lineNo := 0
	yamlStart := 0
	for {
		nl := bytes.IndexByte(b[pos:], '\n')
		lineEnd := len(b)
		nextPos := len(b) + 1
		if nl >= 0 {
			lineEnd = pos + nl
			nextPos = lineEnd + 1
		}
		line := b[pos:lineEnd]
		if len(line) > 0 && line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}
		if lineNo == 0 {
			if string(line) != "---" {
				return nil, nil, errFrontmatterStart
			}
			yamlStart = nextPos
		} else {
			if string(line) == "---" || string(line) == "..." {
				if pos-yamlStart > maxHeaderBytes {
					return nil, nil, errFrontmatterTooBig
				}
				var rest []byte
				if nextPos <= len(b) {
					rest = b[nextPos:]
				}
				return b[yamlStart:pos], rest, nil
			}
			if lineEnd-yamlStart > maxHeaderBytes {
				return nil, nil, errFrontmatterTooBig
			}
		}
		if nextPos > len(b) {
			break
		}
		pos = nextPos
		lineNo++
	}
	return nil, nil, errFrontmatterEnd
}

func sourceLabel(root string) string {
	clean := filepath.Clean(root)
	slash := filepath.ToSlash(clean)
	parts := strings.Split(slash, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		switch strings.ToLower(parts[i]) {
		case ".agents":
			return "agents"
		case ".claude":
			return "claude"
		case ".codex":
			return "codex"
		case ".aigentum":
			return "aigentum"
		}
	}
	label := ""
	if len(parts) > 0 {
		label = parts[len(parts)-1]
	}
	if (label == "" || strings.EqualFold(label, "skills") || label == ".") && len(parts) >= 2 {
		if p := parts[len(parts)-2]; p != "" {
			label = p
		}
	}
	label = cleanText(label, false)
	if label == "" || label == "." || label == ".." {
		return "skills"
	}
	return label
}

func cleanRealPath(p string) string {
	c := filepath.Clean(p)
	if runtime.GOOS == "windows" {
		vol := filepath.VolumeName(c)
		if len(vol) >= 2 && vol[1] == ':' && vol[0] >= 'a' && vol[0] <= 'z' {
			c = strings.ToUpper(vol[:1]) + c[1:]
		}
	}
	return c
}

func pathKey(p string) string {
	c := cleanRealPath(p)
	if runtime.GOOS == "windows" {
		return strings.ToLower(c)
	}
	return c
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return pathKey(a) == pathKey(b)
}

func withinDir(base, target string) bool {
	if base == "" || target == "" {
		return false
	}
	b := pathKey(base)
	t := pathKey(target)
	if b == t {
		return true
	}
	rel, err := filepath.Rel(b, t)
	if err != nil || filepath.IsAbs(rel) || filepath.VolumeName(rel) != "" {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func isControlRune(r rune) bool {
	return r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == 0xfeff
}

// stripANSISequences 移除 CSI、OSC、DCS 等 ANSI/VT 转义序列。
func stripANSISequences(s string) string {
	r := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(r); {
		c := r[i]
		if c == 0x1b {
			if i+1 >= len(r) {
				break
			}
			next := r[i+1]
			switch {
			case next == '[': // CSI
				i += 2
				for i < len(r) {
					ch := r[i]
					i++
					if ch >= 0x40 && ch <= 0x7e {
						break
					}
				}
			case next == ']' || next == 'P' || next == 'X' || next == '^' || next == '_': // OSC/DCS/SOS/PM/APC
				i += 2
				for i < len(r) {
					if r[i] == 0x07 {
						i++
						break
					}
					if r[i] == 0x1b && i+1 < len(r) && r[i+1] == '\\' {
						i += 2
						break
					}
					if r[i] == 0x9c {
						i++
						break
					}
					i++
				}
			default:
				i += 2
				if next >= 0x20 && next <= 0x2f {
					for i < len(r) && r[i] >= 0x20 && r[i] <= 0x2f {
						i++
					}
					if i < len(r) {
						i++
					}
				}
			}
			continue
		}
		if c == 0x9b { // C1 CSI
			i++
			for i < len(r) {
				ch := r[i]
				i++
				if ch >= 0x40 && ch <= 0x7e {
					break
				}
			}
			continue
		}
		b.WriteRune(c)
		i++
	}
	return b.String()
}

// cleanText 去除 ANSI 与控制字符。keepNewTab 为 true 时保留换行与 tab，否则折叠为单个空格分隔。
func cleanText(s string, keepNewTab bool) string {
	s = stripANSISequences(s)
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\r' {
			continue
		}
		if r == '\n' || r == '\t' {
			if keepNewTab {
				b.WriteRune(r)
			} else {
				b.WriteByte(' ')
			}
			continue
		}
		if isControlRune(r) || isBidiRune(r) {
			continue
		}
		b.WriteRune(r)
	}
	if !keepNewTab {
		return strings.Join(strings.Fields(b.String()), " ")
	}
	return b.String()
}

func isBidiRune(r rune) bool {
	switch {
	case r >= 0x202a && r <= 0x202e:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	case r == 0x200e || r == 0x200f || r == 0x061c:
		return true
	}
	return false
}
