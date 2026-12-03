// Package schedules reads the recurring and one-shot tasks that the claude
// sessions open on this PC scheduled with CronCreate (for example "commit and
// push every hour"), so the phone can show them as a timeline.
//
// Claude Code keeps those jobs in memory only; they are rebuilt here from each
// live session's transcript: CronCreate and CronDelete calls, and the prompt the
// session receives each time a job fires.
package schedules

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	keepFires     = 12
	upcomingN     = 3
	resultMax     = 400
	promptMax     = 600
	defaultMaxAge = 30 * 24 * time.Hour
	// EndedTTL is how long a deleted, expired or already fired one-shot job stays
	// listed, marked as ended.
	EndedTTL = 30 * time.Minute
)

// Fire is one past run of a job.
type Fire struct {
	At int64 `json:"at"`
	// Result is the last thing the session said about this run, e.g. the commit hash.
	Result string `json:"result,omitempty"`
}

// Sources of a Job.
const (
	// SourceClaude marks a CronCreate job of a live claude session.
	SourceClaude = "claude-session"
	// SourceBot marks a job of this bot's own scheduler (agente-bot programar).
	SourceBot = "bot"
)

// Job is one scheduled task, as the phone shows it.
type Job struct {
	ID        string `json:"id"`
	Engine    string `json:"engine"`
	Source    string `json:"source"`
	Kind      string `json:"kind,omitempty"`
	SessionID string `json:"session_id"`
	PID       int    `json:"pid"`
	Project   string `json:"project"`
	Cron      string `json:"cron"`
	Human     string `json:"human,omitempty"`
	Prompt    string `json:"prompt"`
	Recurring bool   `json:"recurring"`
	CreatedAt int64  `json:"created_at"`
	ExpiresAt int64  `json:"expires_at,omitempty"`
	Fires     []Fire `json:"fires,omitempty"`
	// Upcoming are the next runs, in unix milliseconds. Claude delays each job
	// by a fixed offset of its own, estimated from the runs seen so far.
	Upcoming []int64 `json:"upcoming,omitempty"`
	// EndedAt is when the job stopped (deleted, expired or a one-shot that ran).
	EndedAt int64 `json:"ended_at,omitempty"`
	// Running marks a bot job running right now.
	Running bool `json:"running,omitempty"`
	// Cancelable says the phone can cancel it (bot jobs only).
	Cancelable bool `json:"cancelable,omitempty"`
}

type liveSession struct {
	pid       int
	sessionID string
	cwd       string
}

type jobState struct {
	Job
	spec       *cronSpec
	firstAt    int64 // nextFireAt Claude reported on creation, unix ms
	fullPrompt string
	deletedAt  int64
}

// transcript is the parse state of one session's transcript file.
type transcript struct {
	offset  int64
	jobs    map[string]*jobState
	order   []string
	pending map[string]map[string]any // tool_use id -> CronCreate input
	pendDel map[string]string         // tool_use id -> job id
	current *Fire
	curJob  *jobState
}

// Scanner keeps the parse state between scans, so each scan only reads the
// lines appended since the previous one.
type Scanner struct {
	mu        sync.Mutex
	claudeDir string
	files     map[string]*transcript
	now       func() time.Time
}

func NewScanner(claudeDir string) *Scanner {
	if claudeDir == "" {
		home, _ := os.UserHomeDir()
		claudeDir = filepath.Join(home, ".claude")
	}
	return &Scanner{claudeDir: claudeDir, files: make(map[string]*transcript), now: time.Now}
}

// Scan lists the jobs of every live session, next run first.
func (s *Scanner) Scan() []Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	seen := make(map[string]bool)
	var out []Job
	for _, sess := range s.liveSessions() {
		path := s.transcriptPath(sess)
		if path == "" {
			continue
		}
		seen[path] = true
		tr := s.files[path]
		if tr == nil {
			tr = &transcript{
				jobs:    make(map[string]*jobState),
				pending: make(map[string]map[string]any),
				pendDel: make(map[string]string),
			}
			s.files[path] = tr
		}
		tr.read(path)
		for _, id := range tr.order {
			js := tr.jobs[id]
			j := js.Job
			j.EndedAt = js.endedAt(now)
			if j.EndedAt > 0 && now.Sub(time.UnixMilli(j.EndedAt)) > EndedTTL {
				continue
			}
			j.SessionID, j.PID, j.Project = sess.sessionID, sess.pid, filepath.Base(sess.cwd)
			j.Fires = append([]Fire(nil), js.Fires...)
			if j.EndedAt == 0 {
				j.Upcoming = js.upcoming(now)
			}
			out = append(out, j)
		}
	}
	for path := range s.files {
		if !seen[path] {
			delete(s.files, path)
		}
	}
	sort.SliceStable(out, func(i, k int) bool {
		if (out[i].EndedAt == 0) != (out[k].EndedAt == 0) {
			return out[i].EndedAt == 0
		}
		return firstOr(out[i].Upcoming) < firstOr(out[k].Upcoming)
	})
	return out
}

func firstOr(v []int64) int64 {
	if len(v) == 0 {
		return 1 << 62
	}
	return v[0]
}

// Signature changes when a job, a run or a result changes.
func Signature(jobs []Job) string {
	var sb strings.Builder
	for _, j := range jobs {
		sb.WriteString(j.ID)
		sb.WriteByte(':')
		sb.WriteString(strconv.Itoa(len(j.Fires)))
		if n := len(j.Fires); n > 0 {
			sb.WriteString(j.Fires[n-1].Result)
		}
		sb.WriteString(strconv.FormatInt(firstOr(j.Upcoming), 10))
		sb.WriteString(strconv.FormatInt(j.EndedAt, 10))
		sb.WriteString(strconv.FormatBool(j.Running))
		sb.WriteByte(';')
	}
	return sb.String()
}

// liveSessions reads ~/.claude/sessions/<pid>.json, keeping the ones whose
// process still runs (same start time: PIDs get reused).
func (s *Scanner) liveSessions() []liveSession {
	matches, _ := filepath.Glob(filepath.Join(s.claudeDir, "sessions", "*.json"))
	var out []liveSession
	for _, m := range matches {
		raw, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		var f struct {
			PID       int    `json:"pid"`
			SessionID string `json:"sessionId"`
			CWD       string `json:"cwd"`
			ProcStart string `json:"procStart"`
		}
		if json.Unmarshal(raw, &f) != nil || f.PID <= 1 || f.SessionID == "" {
			continue
		}
		if start, ok := procStart(f.PID); !ok || (f.ProcStart != "" && start != f.ProcStart) {
			continue
		}
		out = append(out, liveSession{pid: f.PID, sessionID: f.SessionID, cwd: f.CWD})
	}
	return out
}

var nonAlnum = regexp.MustCompile(`[^a-zA-Z0-9]`)

func (s *Scanner) transcriptPath(sess liveSession) string {
	p := filepath.Join(s.claudeDir, "projects", nonAlnum.ReplaceAllString(sess.cwd, "-"), sess.sessionID+".jsonl")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	if m, _ := filepath.Glob(filepath.Join(s.claudeDir, "projects", "*", sess.sessionID+".jsonl")); len(m) > 0 {
		return m[0]
	}
	return ""
}

// procStart returns field 22 of /proc/<pid>/stat, the process start time.
func procStart(pid int) (string, bool) {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return "", false
	}
	s := string(raw)
	end := strings.LastIndexByte(s, ')')
	if end < 0 {
		return "", false
	}
	f := strings.Fields(s[end+1:])
	if len(f) < 20 {
		return "", false
	}
	return f[19], true
}

func (tr *transcript) read(path string) {
	fh, err := os.Open(path)
	if err != nil {
		return
	}
	defer fh.Close()
	if st, err := fh.Stat(); err == nil && st.Size() < tr.offset {
		// Rewritten from scratch: parse again.
		*tr = transcript{jobs: make(map[string]*jobState), pending: make(map[string]map[string]any), pendDel: make(map[string]string)}
	}
	if _, err := fh.Seek(tr.offset, 0); err != nil {
		return
	}
	r := bufio.NewReaderSize(fh, 256*1024)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			// A partial last line is read again next time.
			return
		}
		tr.offset += int64(len(line))
		tr.line(line)
	}
}

var (
	markCron   = []byte("Cron")
	markMeta   = []byte(`"isMeta":true`)
	markAssist = []byte(`"type":"assistant"`)
	markUser   = []byte(`"type":"user"`)
	markResult = []byte(`"tool_result"`)
)

type entry struct {
	Type          string          `json:"type"`
	IsMeta        bool            `json:"isMeta"`
	IsSidechain   bool            `json:"isSidechain"`
	Timestamp     string          `json:"timestamp"`
	Message       json.RawMessage `json:"message"`
	ToolUseResult json.RawMessage `json:"toolUseResult"`
}

type block struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Text      string          `json:"text"`
}

func (tr *transcript) line(raw []byte) {
	relevant := bytes.Contains(raw, markCron) || bytes.Contains(raw, markMeta) ||
		(tr.current != nil && (bytes.Contains(raw, markAssist) || bytes.Contains(raw, markUser))) ||
		(len(tr.pending)+len(tr.pendDel) > 0 && bytes.Contains(raw, markResult))
	if !relevant {
		return
	}
	var e entry
	if json.Unmarshal(raw, &e) != nil || e.IsSidechain {
		return
	}
	var msg struct {
		Content json.RawMessage `json:"content"`
	}
	_ = json.Unmarshal(e.Message, &msg)
	var text string
	var blocks []block
	if json.Unmarshal(msg.Content, &text) != nil {
		_ = json.Unmarshal(msg.Content, &blocks)
	}
	at := parseTime(e.Timestamp)

	switch e.Type {
	case "assistant":
		for _, b := range blocks {
			switch {
			case b.Type == "tool_use" && b.Name == "CronCreate":
				var in map[string]any
				_ = json.Unmarshal(b.Input, &in)
				tr.pending[b.ID] = in
			case b.Type == "tool_use" && b.Name == "CronDelete":
				var in struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(b.Input, &in)
				tr.pendDel[b.ID] = in.ID
			case b.Type == "text" && tr.current != nil && strings.TrimSpace(b.Text) != "":
				tr.current.Result = clip(firstParagraph(b.Text), resultMax)
			}
		}
	case "user":
		if text == "" {
			for _, b := range blocks {
				if b.Type == "text" && text == "" {
					text = b.Text
				}
			}
		}
		for _, b := range blocks {
			if b.Type != "tool_result" {
				continue
			}
			if in, ok := tr.pending[b.ToolUseID]; ok {
				delete(tr.pending, b.ToolUseID)
				tr.created(in, e.ToolUseResult, at)
			}
			if id, ok := tr.pendDel[b.ToolUseID]; ok {
				delete(tr.pendDel, b.ToolUseID)
				if js := tr.jobs[id]; js != nil && !bytes.Contains(e.ToolUseResult, []byte("error")) && js.deletedAt == 0 {
					js.deletedAt = at.UnixMilli()
				}
			}
		}
		if text == "" {
			return
		}
		if e.IsMeta {
			if js := tr.match(text); js != nil {
				js.Fires = append(js.Fires, Fire{At: at.UnixMilli()})
				if len(js.Fires) > keepFires {
					js.Fires = js.Fires[len(js.Fires)-keepFires:]
				}
				tr.current, tr.curJob = &js.Fires[len(js.Fires)-1], js
				return
			}
		}
		if !e.IsMeta && !hasToolResult(blocks) {
			// The person wrote: what follows is no longer about the run.
			tr.current, tr.curJob = nil, nil
		}
	}
}

func hasToolResult(blocks []block) bool {
	for _, b := range blocks {
		if b.Type == "tool_result" {
			return true
		}
	}
	return false
}

func (tr *transcript) created(in map[string]any, result json.RawMessage, at time.Time) {
	var res struct {
		ID         string  `json:"id"`
		HumanSched string  `json:"humanSchedule"`
		Recurring  *bool   `json:"recurring"`
		NextFireAt float64 `json:"nextFireAt"`
		MaxAgeMs   float64 `json:"maxAgeMs"`
	}
	if json.Unmarshal(result, &res) != nil || res.ID == "" {
		return
	}
	cron, _ := in["cron"].(string)
	prompt, _ := in["prompt"].(string)
	recurring, _ := in["recurring"].(bool)
	if res.Recurring != nil {
		recurring = *res.Recurring
	}
	spec, _ := parseCron(cron)
	maxAge := time.Duration(res.MaxAgeMs) * time.Millisecond
	if maxAge <= 0 {
		maxAge = defaultMaxAge
	}
	js := &jobState{
		Job: Job{
			ID: res.ID, Engine: "claude", Source: SourceClaude, Cron: cron, Human: res.HumanSched,
			Prompt: clip(prompt, promptMax), Recurring: recurring,
			CreatedAt: at.UnixMilli(), ExpiresAt: at.Add(maxAge).UnixMilli(),
		},
		spec:    spec,
		firstAt: int64(res.NextFireAt),
	}
	js.fullPrompt = strings.TrimSpace(prompt)
	if _, ok := tr.jobs[res.ID]; !ok {
		tr.order = append(tr.order, res.ID)
	}
	tr.jobs[res.ID] = js
}

// match finds the job whose prompt the session just received.
func (tr *transcript) match(text string) *jobState {
	text = strings.TrimSpace(text)
	for i := len(tr.order) - 1; i >= 0; i-- {
		js := tr.jobs[tr.order[i]]
		if js.deletedAt == 0 && js.fullPrompt == text {
			return js
		}
	}
	return nil
}

// endedAt is when the job stopped running, or 0 while it is active.
func (js *jobState) endedAt(now time.Time) int64 {
	switch {
	case js.deletedAt > 0:
		return js.deletedAt
	case !js.Recurring && len(js.Fires) > 0:
		return js.Fires[len(js.Fires)-1].At
	case js.ExpiresAt > 0 && now.UnixMilli() > js.ExpiresAt:
		return js.ExpiresAt
	}
	return 0
}

// upcoming estimates the next runs. Claude fires each job a fixed delay after
// its cron slot; that delay is measured on the last run seen, or on the first
// run time Claude announced.
func (js *jobState) upcoming(now time.Time) []int64 {
	if js.spec == nil {
		if js.firstAt > now.UnixMilli() {
			return []int64{js.firstAt}
		}
		return nil
	}
	var offset time.Duration
	switch {
	case len(js.Fires) > 0:
		last := time.UnixMilli(js.Fires[len(js.Fires)-1].At).Local()
		if slot := js.spec.prev(last); !slot.IsZero() {
			offset = last.Sub(slot)
		}
	case js.firstAt > 0:
		created := time.UnixMilli(js.CreatedAt).Local()
		if slot := js.spec.next(created.Add(-time.Minute)); !slot.IsZero() {
			offset = time.UnixMilli(js.firstAt).Sub(slot)
		}
	}
	if offset < 0 {
		offset = 0
	}
	n := upcomingN
	if !js.Recurring {
		n = 1
	}
	var out []int64
	slot := now.Add(-offset).Local()
	for len(out) < n {
		slot = js.spec.next(slot)
		if slot.IsZero() {
			break
		}
		at := slot.Add(offset).UnixMilli()
		if js.ExpiresAt > 0 && at > js.ExpiresAt {
			break
		}
		out = append(out, at)
	}
	return out
}

func parseTime(s string) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	return time.Now()
}

func firstParagraph(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, "\n\n"); i > 0 {
		return s[:i]
	}
	return s
}

func clip(s string, max int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > max {
		return string(r[:max-1]) + "…"
	}
	return s
}
