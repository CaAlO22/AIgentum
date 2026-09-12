// Package mem 实现分层记忆机制：
//   - 项目记忆：<workDir>/.aigentum/memory.md（纯 Markdown，全量注入系统提示词）
//   - 持久记忆：~/.config/aigentum/memory.json（用户级，跨项目）。
//     其中 kind=environment 的条目（/init 生成的环境信息）全量注入系统提示词；
//     其余条目（用户事实/偏好等）经 RAG 检索（见 rag.go）按需注入。
package mem

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// 记忆条目种类。
const (
	KindEnvironment = "environment" // 环境信息（/init 生成，全量注入系统提示词）
	KindFact        = "fact"        // 用户相关事实
	KindPreference  = "preference"  // 用户偏好
)

// Entry 一条持久记忆条目。
type Entry struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// storeFile 持久记忆文件结构。
type storeFile struct {
	Seq     int     `json:"seq"`
	Entries []Entry `json:"entries"`
}

// Store 持久记忆库。所有方法并发安全。
type Store struct {
	mu      sync.Mutex
	path    string
	entries []Entry
	seq     int
	index   *ragIndex // 检索索引缓存；写操作后置 nil 重建
}

// UserStorePath 返回持久记忆文件路径（用户级 aigentum 目录，
// 与用户级 config.json 同级）。
func UserStorePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot resolve user home dir: %w", err)
	}
	return filepath.Join(home, ".config", "aigentum", "memory.json"), nil
}

// OpenUserStore 打开用户级持久记忆库（文件不存在时创建）。
func OpenUserStore() (*Store, error) {
	path, err := UserStorePath()
	if err != nil {
		return nil, err
	}
	return OpenStore(path)
}

// OpenStore 打开（必要时创建）指定路径的持久记忆库。
func OpenStore(path string) (*Store, error) {
	s := &Store{path: path}
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		var f storeFile
		if err := json.Unmarshal(data, &f); err != nil {
			return nil, fmt.Errorf("parse memory store %s: %w", path, err)
		}
		s.entries = f.Entries
		s.seq = f.Seq
	case os.IsNotExist(err):
		// 首次使用：落盘创建空库
		if err := s.persistLocked(); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("read memory store %s: %w", path, err)
	}
	if s.seq == 0 {
		s.seq = len(s.entries)
	}
	return s, nil
}

// persistLocked 落盘（调用方需持锁）。
func (s *Store) persistLocked() error {
	if dir := filepath.Dir(s.path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create memory dir %s: %w", dir, err)
		}
	}
	data, err := json.MarshalIndent(storeFile{Seq: s.seq, Entries: s.entries}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.path, data, 0o644)
}

// normalizeKind 规范化条目种类，空值默认 fact。
func normalizeKind(kind string) (string, error) {
	switch kind {
	case "":
		return KindFact, nil
	case KindEnvironment, KindFact, KindPreference:
		return kind, nil
	default:
		return "", fmt.Errorf("invalid kind %q (environment|fact|preference)", kind)
	}
}

// Add 新增一条记忆并落盘。
func (s *Store) Add(kind, content string) (Entry, error) {
	kind, err := normalizeKind(kind)
	if err != nil {
		return Entry{}, err
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return Entry{}, fmt.Errorf("memory content must not be empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.seq++
	e := Entry{
		ID:        fmt.Sprintf("m%d", s.seq),
		Kind:      kind,
		Content:   content,
		CreatedAt: now,
		UpdatedAt: now,
	}
	s.entries = append(s.entries, e)
	s.index = nil
	if err := s.persistLocked(); err != nil {
		return Entry{}, err
	}
	return e, nil
}

// Update 按 id 更新记忆内容（kind 可选同步更新）。
func (s *Store) Update(id, kind, content string) (Entry, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return Entry{}, fmt.Errorf("memory content must not be empty")
	}
	if kind != "" {
		if _, err := normalizeKind(kind); err != nil {
			return Entry{}, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.entries {
		if s.entries[i].ID == id {
			if kind != "" {
				s.entries[i].Kind = kind
			}
			s.entries[i].Content = content
			s.entries[i].UpdatedAt = time.Now()
			s.index = nil
			if err := s.persistLocked(); err != nil {
				return Entry{}, err
			}
			return s.entries[i], nil
		}
	}
	return Entry{}, fmt.Errorf("memory entry %q not found", id)
}

// Delete 按 id 删除记忆，返回是否删除成功。
func (s *Store) Delete(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.entries {
		if s.entries[i].ID == id {
			s.entries = append(s.entries[:i], s.entries[i+1:]...)
			s.index = nil
			return true, s.persistLocked()
		}
	}
	return false, nil
}

// List 返回全部记忆条目副本。
func (s *Store) List() []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Entry, len(s.entries))
	copy(out, s.entries)
	return out
}

// Environment 返回 kind=environment 的条目（注入系统提示词用）。
func (s *Store) Environment() []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Entry
	for _, e := range s.entries {
		if e.Kind == KindEnvironment {
			out = append(out, e)
		}
	}
	return out
}

// ReplaceEnvironment 用 content 替换全部 environment 条目（/init 重复执行时
// 避免环境信息堆积陈旧副本），返回新条目。
func (s *Store) ReplaceEnvironment(content string) (Entry, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return Entry{}, fmt.Errorf("environment report must not be empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.entries[:0]
	for _, e := range s.entries {
		if e.Kind != KindEnvironment {
			kept = append(kept, e)
		}
	}
	now := time.Now()
	s.seq++
	entry := Entry{
		ID:        fmt.Sprintf("m%d", s.seq),
		Kind:      KindEnvironment,
		Content:   content,
		CreatedAt: now,
		UpdatedAt: now,
	}
	s.entries = append(kept, entry)
	s.index = nil
	if err := s.persistLocked(); err != nil {
		return Entry{}, err
	}
	return entry, nil
}

// Search RAG 检索与 query 最相关的 n 条记忆（相似度低于阈值的结果被过滤）。
func (s *Store) Search(query string, n int) []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.entries) == 0 || strings.TrimSpace(query) == "" || n <= 0 {
		return nil
	}
	if s.index == nil {
		s.index = buildIndex(s.entries)
	}
	return s.index.search(query, n)
}

// SearchAdaptive 自适应 RAG 检索（引擎每轮注入用）：基础取前 3 条，
// 排位第 4、5 的结果若相似度不低于第 3 条的 90% 则一并选入（3~5 条）。
func (s *Store) SearchAdaptive(query string) []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.entries) == 0 || strings.TrimSpace(query) == "" {
		return nil
	}
	if s.index == nil {
		s.index = buildIndex(s.entries)
	}
	return s.index.searchAdaptive(query)
}

// ---- 项目记忆（.aigentum/memory.md） ----

// ProjectMemoryPath 返回项目记忆文件路径。
func ProjectMemoryPath(workDir string) string {
	return filepath.Join(workDir, ".aigentum", "memory.md")
}

// LoadProjectMemory 读取项目记忆全文；不存在时返回空串。
func LoadProjectMemory(workDir string) string {
	data, err := os.ReadFile(ProjectMemoryPath(workDir))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// AppendProjectMemory 向项目记忆追加一段内容（自动补换行）。
func AppendProjectMemory(workDir, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return fmt.Errorf("memory content must not be empty")
	}
	path := ProjectMemoryPath(workDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	existing, _ := os.ReadFile(path)
	if len(existing) > 0 && !strings.HasSuffix(string(existing), "\n") {
		if _, err := f.WriteString("\n"); err != nil {
			return err
		}
	}
	_, err = f.WriteString(text + "\n")
	return err
}

// OverwriteProjectMemory 全量覆写项目记忆。
func OverwriteProjectMemory(workDir, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return fmt.Errorf("memory content must not be empty")
	}
	path := ProjectMemoryPath(workDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(text+"\n"), 0o644)
}
