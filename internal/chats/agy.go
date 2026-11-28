package chats

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"agente-bot/internal/config"
)

type AgyConversation struct {
	ConversationID   string `json:"conversation_id"`
	Title            string `json:"title"`
	LastModifiedTime string `json:"last_modified_time"`
	WorkspaceURIs    string `json:"workspace_uris"`
}

func ListAgyConversations(cfg *config.Config, limit int) []AgyConversation {
	if _, err := os.Stat(cfg.DBPath); err != nil {
		return nil
	}
	query := "SELECT conversation_id, title, last_modified_time, workspace_uris FROM conversation_summaries ORDER BY last_modified_time DESC"
	cmd := exec.Command("sqlite3", "-json", cfg.DBPath, query)
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return nil
	}
	var rows []AgyConversation
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil
	}
	for i := range rows {
		rows[i].Title = strings.Join(strings.Fields(rows[i].Title), " ")
		if rows[i].Title == "" {
			rows[i].Title = firstUserMessage(rows[i].ConversationID)
		}
	}
	if limit > 0 && len(rows) > limit {
		return rows[:limit]
	}
	return rows
}

func GetAgyConversationTitle(cfg *config.Config, convID string) string {
	for _, c := range ListAgyConversations(cfg, 0) {
		if c.ConversationID == convID && c.Title != "" {
			return c.Title
		}
	}
	if len(convID) >= 8 {
		return "Chat (" + convID[:8] + "…)"
	}
	return "Chat AGY"
}

// GetAgyConversationPreview extracts the last few user/assistant messages from
// the local agy transcript.jsonl without spending any LLM tokens.
func GetAgyConversationPreview(convID string, maxMsgs int) string {
	home, err := os.UserHomeDir()
	if err != nil || convID == "" {
		return ""
	}
	p := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated", "logs", "transcript.jsonl")
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()

	type entry struct {
		Type    string `json:"type"`
		Content string `json:"content"`
	}
	var msgs []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for sc.Scan() {
		var e entry
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		text := strings.Join(strings.Fields(e.Content), " ")
		if text == "" {
			continue
		}
		if len([]rune(text)) > 140 {
			text = string([]rune(text)[:140]) + "…"
		}
		switch e.Type {
		case "USER_INPUT":
			msgs = append(msgs, "Tú: "+text)
		case "PLANNER_RESPONSE":
			msgs = append(msgs, "IA: "+text)
		}
	}
	if len(msgs) == 0 {
		return ""
	}
	if maxMsgs > 0 && len(msgs) > maxMsgs {
		msgs = msgs[len(msgs)-maxMsgs:]
	}
	return strings.Join(msgs, "\n")
}

// firstUserMessage titles chats started from the app: headless AGY runs never
// get a summary title, so the request itself is the best label.
func firstUserMessage(convID string) string {
	home, err := os.UserHomeDir()
	if err != nil || convID == "" {
		return ""
	}
	f, err := os.Open(filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated", "logs", "transcript.jsonl"))
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for sc.Scan() {
		var e struct {
			Type    string `json:"type"`
			Content string `json:"content"`
		}
		if json.Unmarshal(sc.Bytes(), &e) != nil || e.Type != "USER_INPUT" {
			continue
		}
		text := e.Content
		if i := strings.Index(text, "<USER_REQUEST>"); i >= 0 {
			text = text[i+len("<USER_REQUEST>"):]
		}
		if i := strings.Index(text, "[Mobile:"); i >= 0 {
			text = text[:i]
		}
		if i := strings.Index(text, "</USER_REQUEST>"); i >= 0 {
			text = text[:i]
		}
		text = strings.Join(strings.Fields(text), " ")
		if text == "" {
			continue
		}
		if r := []rune(text); len(r) > 60 {
			text = string(r[:60]) + "…"
		}
		return text
	}
	return ""
}

// AgyConversationExists reports whether AGY still has the conversation's data file.
// Its summaries database keeps rows for conversations whose files were deleted.
func AgyConversationExists(cfg *config.Config, convID string) bool {
	_, err := os.Stat(filepath.Join(cfg.BaseCLIDir, "conversations", convID+".db"))
	return err == nil
}

// NewestAgyConversationSince returns the conversation whose data file changed
// last at or after since. A fresh chat has no summary title yet, so the
// summaries database cannot identify it.
func NewestAgyConversationSince(cfg *config.Config, since time.Time) string {
	entries, err := os.ReadDir(filepath.Join(cfg.BaseCLIDir, "conversations"))
	if err != nil {
		return ""
	}
	var bestID string
	var bestTime time.Time
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".db") {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().Before(since) || !info.ModTime().After(bestTime) {
			continue
		}
		bestID, bestTime = strings.TrimSuffix(name, ".db"), info.ModTime()
	}
	return bestID
}
