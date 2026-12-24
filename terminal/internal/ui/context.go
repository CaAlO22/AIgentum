package ui

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"aigentum/terminal/internal/agent"
)

const (
	contextMaxTurns = 4
	contextMaxBytes = 16 * 1024
)

type contextTurn struct {
	Q string `json:"q"`
	A string `json:"a"`
}

type contextFile struct {
	SessionID string        `json:"session_id"`
	PaneID    string        `json:"pane_id"`
	Turns     []contextTurn `json:"turns"`
}

type paneContextStore struct {
	path      string
	sessionID string
	paneID    string
}

func newPaneContextStore(bridgeDir, sessionID, paneID string) *paneContextStore {
	if !bridgeDirOK(bridgeDir) || !tokenIDRE.MatchString(sessionID) || !paneIDRE.MatchString(paneID) {
		return nil
	}
	return &paneContextStore{
		path:      filepath.Join(bridgeDir, "ctx_"+sessionID+"_"+paneID+".json"),
		sessionID: sessionID,
		paneID:    paneID,
	}
}

func (s *paneContextStore) loadTurns() []contextTurn {
	if s == nil {
		return nil
	}
	data, err := os.ReadFile(s.path)
	if err != nil || len(data) > 64*1024 {
		return nil
	}
	var cf contextFile
	if json.Unmarshal(data, &cf) != nil || cf.SessionID != s.sessionID || cf.PaneID != s.paneID {
		return nil
	}
	return trimContextTurns(cf.Turns)
}

func trimContextTurns(turns []contextTurn) []contextTurn {
	out := make([]contextTurn, 0, len(turns))
	for _, t := range turns {
		q := clampUTF8Bytes(t.Q, 4096)
		a := clampUTF8Bytes(t.A, 8192)
		if q == "" || a == "" {
			continue
		}
		out = append(out, contextTurn{Q: q, A: a})
	}
	if len(out) > contextMaxTurns {
		out = out[len(out)-contextMaxTurns:]
	}
	for len(out) > 0 {
		total := 0
		for _, t := range out {
			total += len(t.Q) + len(t.A)
		}
		if total <= contextMaxBytes {
			break
		}
		out = out[1:]
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func clampUTF8Bytes(s string, maxBytes int) string {
	s = cleanText(s)
	for len(s) > maxBytes && len(s) > 0 {
		_, sz := decodeLastRune(s)
		s = s[:len(s)-sz]
	}
	return s
}

func decodeLastRune(s string) (rune, int) {
	for i := len(s) - 1; i >= 0; i-- {
		b := s[i]
		if b < 0x80 || b >= 0xC0 {
			r := []rune(s[i:])
			if len(r) > 0 {
				return r[0], len(s) - i
			}
			return 0, 1
		}
	}
	return 0, len(s)
}

func (s *paneContextStore) loadHistory() []agent.Turn {
	turns := s.loadTurns()
	out := make([]agent.Turn, 0, len(turns))
	for _, t := range turns {
		out = append(out, agent.Turn{Question: t.Q, Answer: t.A})
	}
	return out
}

func (s *paneContextStore) append(q, a string) {
	if s == nil {
		return
	}
	turns := s.loadTurns()
	turns = append(turns, contextTurn{Q: q, A: a})
	turns = trimContextTurns(turns)
	cf := contextFile{SessionID: s.sessionID, PaneID: s.paneID, Turns: turns}
	data, err := json.Marshal(cf)
	if err != nil || len(data) > 48*1024 {
		return
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
	}
}

func (s *paneContextStore) clear() {
	if s == nil {
		return
	}
	if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return
	}
}
