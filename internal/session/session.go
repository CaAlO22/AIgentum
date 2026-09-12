// Package session 实现会话持久化：把对话历史与 TODO 列表以 JSON 文件
// 保存在 <工作目录>/.aigentum/sessions/ 下，支持恢复（resume）与列举。
package session

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"aigentum/internal/llm"
	"aigentum/internal/tools"
)

// DirName 会话存储目录名（位于工作目录的 .aigentum 下）。
const DirName = "sessions"

// Session 一次持久化的会话。
type Session struct {
	ID        string           `json:"id"`
	Model     string           `json:"model"`
	WorkDir   string           `json:"work_dir"`
	CreatedAt time.Time        `json:"created_at"`
	UpdatedAt time.Time        `json:"updated_at"`
	Messages  []llm.Message    `json:"messages"`
	Todos     []tools.TodoItem `json:"todos,omitempty"`
}

// Info 会话摘要（用于列表展示）。
type Info struct {
	ID        string    `json:"id"`
	Model     string    `json:"model"`
	UpdatedAt time.Time `json:"updated_at"`
	Messages  int       `json:"messages"`
	Preview   string    `json:"preview"` // 首条用户消息摘要
}

// Store 会话存储，root 为会话目录（.aigentum/sessions）。
type Store struct {
	root string
}

// NewStore 创建存储。workDir 为空时使用当前工作目录。
func NewStore(workDir string) (*Store, error) {
	if workDir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		workDir = wd
	}
	return &Store{root: filepath.Join(workDir, ".aigentum", DirName)}, nil
}

// Root 返回存储目录。
func (s *Store) Root() string { return s.root }

// NewID 生成会话 ID：时间戳 + 随机后缀，按时间字典序排序。
func NewID() string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return time.Now().Format("20060102-150405") + "-" + hex.EncodeToString(b[:])
}

// Save 原子写入会话文件（tmp + rename）。
func (s *Store) Save(sess *Session) error {
	if sess == nil || sess.ID == "" || len(sess.Messages) == 0 {
		return nil // 空会话不落盘
	}
	if err := os.MkdirAll(s.root, 0o755); err != nil {
		return err
	}
	sess.UpdatedAt = time.Now()
	data, err := json.MarshalIndent(sess, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.root, sess.ID+".tmp")
	final := filepath.Join(s.root, sess.ID+".json")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, final)
}

// Load 按 ID 加载会话。id 为空时加载最近更新的会话。
func (s *Store) Load(id string) (*Session, error) {
	if id == "" {
		infos, err := s.List()
		if err != nil {
			return nil, err
		}
		if len(infos) == 0 {
			return nil, fmt.Errorf("no saved sessions found in %s", s.root)
		}
		id = infos[0].ID
	}
	data, err := os.ReadFile(filepath.Join(s.root, id+".json"))
	if err != nil {
		return nil, fmt.Errorf("load session %q: %w", id, err)
	}
	var sess Session
	if err := json.Unmarshal(data, &sess); err != nil {
		return nil, fmt.Errorf("parse session %q: %w", id, err)
	}
	return &sess, nil
}

// List 列出全部会话摘要，按更新时间倒序。
func (s *Store) List() ([]Info, error) {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var infos []Info
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.root, e.Name()))
		if err != nil {
			continue
		}
		var sess Session
		if err := json.Unmarshal(data, &sess); err != nil {
			continue
		}
		infos = append(infos, Info{
			ID:        sess.ID,
			Model:     sess.Model,
			UpdatedAt: sess.UpdatedAt,
			Messages:  len(sess.Messages),
			Preview:   previewOf(sess.Messages),
		})
	}
	sort.Slice(infos, func(i, j int) bool { return infos[i].UpdatedAt.After(infos[j].UpdatedAt) })
	return infos, nil
}

// previewOf 取首条用户消息的前 60 字符作为摘要。
func previewOf(msgs []llm.Message) string {
	for _, m := range msgs {
		if m.Role != llm.RoleUser {
			continue
		}
		p := m.Content
		if len(p) > 60 {
			p = p[:60] + "..."
		}
		return p
	}
	return "(no user message)"
}
