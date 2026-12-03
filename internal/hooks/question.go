package hooks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"agente-bot/internal/config"
	"agente-bot/internal/state"
)

// questionHTTPWait leaves the server room to answer "timeout" itself; it must stay
// below the hook timeout set in ~/.claude/settings.json (660 s).
const questionHTTPWait = 10*time.Minute + 30*time.Second

// RunClaudeQuestionHook is a Claude Code PreToolUse hook for AskUserQuestion.
// With the "mobile_questions" feature on, it sends the questions to the phone
// and, when they are answered there, hands the answers to Claude as the tool's
// input, so the session goes on without anyone at the terminal. Printing
// nothing leaves the question in the terminal as usual.
func RunClaudeQuestionHook(cfg *config.Config, st *state.BotSessionState) {
	if !st.FeatureEnabled("mobile_questions") || os.Getenv("AGENTE_BOT_RUN") == "1" {
		return
	}
	raw, _ := io.ReadAll(os.Stdin)
	var payload struct {
		ToolName  string         `json:"tool_name"`
		ToolInput map[string]any `json:"tool_input"`
		Cwd       string         `json:"cwd"`
	}
	if json.Unmarshal(raw, &payload) != nil || payload.ToolName != "AskUserQuestion" {
		return
	}
	tok := strings.TrimSpace(cfg.MobileWSToken)
	qs, ok := payload.ToolInput["questions"]
	if tok == "" || !ok {
		return
	}
	body, _ := json.Marshal(map[string]any{
		"questions": qs,
		"workspace": filepath.Base(strings.TrimRight(payload.Cwd, `/\`)),
	})
	req, err := http.NewRequest(http.MethodPost, cfg.LocalMobileURL()+"/question", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := (&http.Client{Timeout: questionHTTPWait}).Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	var out struct {
		Status  string            `json:"status"`
		Answers map[string]string `json:"answers"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&out) != nil ||
		out.Status != "answered" || len(out.Answers) == 0 {
		return
	}
	if res, ok := questionHookOutput(payload.ToolInput, out.Answers); ok {
		fmt.Println(res)
	}
}

// questionHookOutput allows the call with the answers filled into its input,
// which Claude Code reads as the person's answers.
func questionHookOutput(input map[string]any, answers map[string]string) (string, bool) {
	updated := make(map[string]any, len(input)+1)
	for k, v := range input {
		updated[k] = v
	}
	updated["answers"] = answers
	b, err := json.Marshal(map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":            "PreToolUse",
			"permissionDecision":       "allow",
			"permissionDecisionReason": "Respondido desde el celular",
			"updatedInput":             updated,
		},
	})
	return string(b), err == nil
}
