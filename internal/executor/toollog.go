package executor

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// ToolLog statuses.
const (
	LogRunning = "running"
	LogDone    = "done"
	LogError   = "error"
	// LogInfo is an entry with no later result to wait for.
	LogInfo = "info"
)

// ToolLog is one entry of the run's activity timeline. A result arrives as a
// second ToolLog with the same ID, which the app merges into the first one.
type ToolLog struct {
	ID     string `json:"id"`
	Engine string `json:"engine,omitempty"`
	Tool   string `json:"tool"`
	Input  string `json:"input,omitempty"`
	Output string `json:"output,omitempty"`
	Status string `json:"status"`
	// Background marks work the CLI left running while it went on (Bash run_in_background).
	Background bool `json:"background,omitempty"`
	// Parent is the tool_use ID of the subagent (Task/Agent) that made this call.
	Parent string `json:"parent,omitempty"`
	// At is when the entry last changed, in unix milliseconds.
	At int64 `json:"at,omitempty"`
}

const (
	logInputMax  = 600
	logOutputMax = 4000
)

// clip keeps the start and the end of long output: errors usually sit at the end.
func clip(s string, max int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	head := max / 3
	tail := max - head
	return string(r[:head]) + fmt.Sprintf("\n… (%d caracteres omitidos) …\n", len(r)-max) + string(r[len(r)-tail:])
}

func claudeToolInput(name string, input map[string]any) string {
	var s string
	switch name {
	case "Bash":
		s = firstString(input, "command")
		if d := firstString(input, "description"); d != "" {
			s = d + "\n$ " + s
		}
	case "Read", "Write", "Edit", "MultiEdit", "NotebookEdit", "LS":
		s = firstString(input, "file_path", "notebook_path", "path")
	case "Grep", "Glob":
		s = firstString(input, "pattern")
		if p := firstString(input, "path"); p != "" {
			s += "  en " + p
		}
	case "WebFetch", "WebSearch":
		s = firstString(input, "url", "query")
	case "Task", "Agent":
		s = firstString(input, "description")
		if t := firstString(input, "subagent_type"); t != "" {
			s = "[" + t + "] " + s
		}
		if p := firstString(input, "prompt"); p != "" {
			s += "\n" + p
		}
	}
	if s == "" && len(input) > 0 {
		b, _ := json.Marshal(input)
		s = string(b)
	}
	return clip(s, logInputMax)
}

func claudeToolUseLog(blk map[string]any, name string, input map[string]any, ev map[string]any) ToolLog {
	id, _ := blk["id"].(string)
	parent, _ := ev["parent_tool_use_id"].(string)
	bg, _ := input["run_in_background"].(bool)
	return ToolLog{
		ID:         id,
		Tool:       name,
		Input:      claudeToolInput(name, input),
		Status:     LogRunning,
		Background: bg,
		Parent:     parent,
	}
}

// claudeToolResultLogs reads the tool_result blocks Claude sends back as a "user" message.
func claudeToolResultLogs(ev map[string]any) []ToolLog {
	msg, _ := ev["message"].(map[string]any)
	content, _ := msg["content"].([]any)
	parent, _ := ev["parent_tool_use_id"].(string)
	var out []ToolLog
	for _, item := range content {
		blk, ok := item.(map[string]any)
		if !ok || blk["type"] != "tool_result" {
			continue
		}
		id, _ := blk["tool_use_id"].(string)
		if id == "" {
			continue
		}
		status := LogDone
		if isErr, _ := blk["is_error"].(bool); isErr {
			status = LogError
		}
		out = append(out, ToolLog{
			ID:     id,
			Output: clip(toolResultText(blk["content"]), logOutputMax),
			Status: status,
			Parent: parent,
		})
	}
	return out
}

func toolResultText(v any) string {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, item := range c {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if t, ok := m["text"].(string); ok {
				parts = append(parts, t)
			} else if typ, _ := m["type"].(string); typ != "" {
				parts = append(parts, "["+typ+"]")
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

// claudeSystemLog shows Claude's system events (background task updates, hooks,
// compaction...) except init, which only lists the session setup.
func claudeSystemLog(ev map[string]any) (ToolLog, bool) {
	sub, _ := ev["subtype"].(string)
	if sub == "" || sub == "init" {
		return ToolLog{}, false
	}
	rest := make(map[string]any, len(ev))
	for k, v := range ev {
		switch k {
		case "type", "subtype", "session_id", "uuid":
			continue
		}
		rest[k] = v
	}
	b, _ := json.Marshal(rest)
	id, _ := ev["uuid"].(string)
	return ToolLog{ID: id, Tool: "system · " + sub, Output: clip(string(b), logOutputMax), Status: LogInfo}, true
}

var (
	agyTimestampLine = regexp.MustCompile(`(?m)^(Created|Completed) At: .*\n?`)
	agyExitCode      = regexp.MustCompile(`Command exited with code (-?\d+)`)
)

// agyTranscriptLog turns a transcript.jsonl row into a timeline entry. GENERIC rows
// are tool results; the model's own text and the user's prompt are left out.
func agyTranscriptLog(row map[string]any) (ToolLog, bool) {
	typ, _ := row["type"].(string)
	content, _ := row["content"].(string)
	idx := fmt.Sprint(row["step_index"])
	l := ToolLog{ID: "agy-" + idx, Status: LogDone}
	switch typ {
	case "GENERIC":
		content = strings.TrimSpace(agyTimestampLine.ReplaceAllString(content, ""))
		l.Tool = "Herramienta"
		if strings.Contains(content, "Command output:") || agyExitCode.MatchString(content) {
			l.Tool = "Comando"
		}
		if m := agyExitCode.FindStringSubmatch(content); m != nil {
			l.Tool += " · exit " + m[1]
		}
		if strings.Contains(content, "Task Description: ") {
			l.Tool = "Tarea en segundo plano"
			l.Background = true
		}
	case "CHECKPOINT":
		l.Tool = "Compactación de contexto"
	case "SYSTEM_MESSAGE":
		l.Tool = "Mensaje del sistema"
	default:
		return ToolLog{}, false
	}
	switch row["status"] {
	case "RUNNING":
		l.Status = LogRunning
	case "ERROR":
		l.Status = LogError
	}
	l.Output = clip(content, logOutputMax)
	return l, true
}

// agyStepLog records the command or file of a stream step_update; its output
// arrives later through the transcript.
func agyStepLog(a Activity) (ToolLog, bool) {
	if a.Detail == "" {
		return ToolLog{}, false
	}
	tool := a.Label
	if i := strings.Index(tool, " · "); i > 0 {
		tool = tool[:i]
	}
	return ToolLog{Tool: tool, Input: clip(a.Detail, logInputMax), Status: LogInfo}, true
}
