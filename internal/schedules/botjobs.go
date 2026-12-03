package schedules

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Kinds of bot jobs.
const (
	// KindPrompt sends Text to the agent of the chat that scheduled it.
	KindPrompt = "prompt"
	// KindCommand runs Text with bash in Dir.
	KindCommand = "command"
)

// MinEvery is the shortest repeat interval accepted.
const MinEvery = time.Minute

// BotJob is a task scheduled through this bot (agente-bot programar). Unlike
// the background sleep of an agent, it lives on disk and survives restarts.
type BotJob struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Engine    string `json:"engine,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Dir       string `json:"dir"`
	Text      string `json:"text"`
	// One of Cron, EveryMs or (one-shot) only NextAt.
	Cron    string `json:"cron,omitempty"`
	EveryMs int64  `json:"every_ms,omitempty"`
	// Remaining runs; 0 means no limit for a repeating job.
	Remaining int    `json:"remaining,omitempty"`
	NextAt    int64  `json:"next_at"`
	CreatedAt int64  `json:"created_at"`
	Fires     []Fire `json:"fires,omitempty"`
	Running   bool   `json:"running,omitempty"`
	EndedAt   int64  `json:"ended_at,omitempty"`
	EndReason string `json:"end_reason,omitempty"`
}

// Recurring reports whether the job runs more than once.
func (j *BotJob) Recurring() bool { return j.Cron != "" || j.EveryMs > 0 }

// Human describes the schedule in Spanish.
func (j *BotJob) Human() string {
	var s string
	switch {
	case j.EveryMs > 0:
		s = "Cada " + humanDuration(time.Duration(j.EveryMs)*time.Millisecond)
	case j.Cron != "":
		s = "Cron " + j.Cron
	default:
		s = "Una vez"
	}
	if j.Recurring() && j.Remaining > 0 {
		s += fmt.Sprintf(" · quedan %d", j.Remaining)
	}
	if j.Kind == KindCommand {
		s += " · comando"
	}
	return s
}

func humanDuration(d time.Duration) string {
	switch {
	case d%(24*time.Hour) == 0:
		return fmt.Sprintf("%d d", d/(24*time.Hour))
	case d%time.Hour == 0:
		return fmt.Sprintf("%d h", d/time.Hour)
	case d >= time.Hour:
		return fmt.Sprintf("%d h %d min", d/time.Hour, (d%time.Hour)/time.Minute)
	default:
		return fmt.Sprintf("%d min", d/time.Minute)
	}
}

// following returns the run after the one at t, or 0 when there is none.
func (j *BotJob) following(t time.Time) int64 {
	switch {
	case j.EveryMs > 0:
		return t.Add(time.Duration(j.EveryMs) * time.Millisecond).UnixMilli()
	case j.Cron != "":
		spec, err := parseCron(j.Cron)
		if err != nil {
			return 0
		}
		if n := spec.next(t.Local()); !n.IsZero() {
			return n.UnixMilli()
		}
	}
	return 0
}

// Upcoming lists the next n runs.
func (j *BotJob) Upcoming(n int) []int64 {
	if j.EndedAt > 0 || j.NextAt == 0 {
		return nil
	}
	out := []int64{j.NextAt}
	limit := n
	if j.Remaining > 0 && j.Remaining < limit {
		limit = j.Remaining
	}
	for len(out) < limit && j.Recurring() {
		next := j.following(time.UnixMilli(out[len(out)-1]))
		if next == 0 {
			break
		}
		out = append(out, next)
	}
	return out
}

// Timeline converts the job to the shape the phone shows.
func (j *BotJob) Timeline() Job {
	return Job{
		ID:         j.ID,
		Engine:     j.Engine,
		Source:     SourceBot,
		SessionID:  j.SessionID,
		Kind:       j.Kind,
		Project:    filepath.Base(j.Dir),
		Cron:       j.Cron,
		Human:      j.Human(),
		Prompt:     clip(j.Text, promptMax),
		Recurring:  j.Recurring(),
		CreatedAt:  j.CreatedAt,
		Fires:      append([]Fire(nil), j.Fires...),
		Upcoming:   j.Upcoming(upcomingN),
		EndedAt:    j.EndedAt,
		Running:    j.Running,
		Cancelable: j.EndedAt == 0,
	}
}

// NewJobRequest is what agente-bot programar sends to the service.
type NewJobRequest struct {
	Kind      string `json:"kind"`
	Engine    string `json:"engine"`
	SessionID string `json:"session_id"`
	Dir       string `json:"dir"`
	Text      string `json:"text"`
	Cron      string `json:"cron,omitempty"`
	EveryMs   int64  `json:"every_ms,omitempty"`
	// AtMs is the first run; 0 means right away for "every", the next slot for cron.
	AtMs  int64 `json:"at_ms,omitempty"`
	Times int   `json:"times,omitempty"`
}

// Store keeps the bot jobs in a JSON file.
type Store struct {
	mu   sync.Mutex
	path string
	jobs []*BotJob
	now  func() time.Time
}

// OpenStore loads path. Jobs that were running when the service stopped are
// marked interrupted: rerunning them could repeat a commit or a push.
func OpenStore(path string) *Store {
	s := &Store{path: path, now: time.Now}
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &s.jobs)
	}
	for _, j := range s.jobs {
		if j.Running {
			j.Running = false
			if n := len(j.Fires); n > 0 && j.Fires[n-1].Result == "" {
				j.Fires[n-1].Result = "Interrumpida: se reinició el servicio"
			}
			s.advance(j)
		}
	}
	s.saveLocked()
	return s
}

func newJobID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Add validates and stores a new job.
func (s *Store) Add(r NewJobRequest) (*BotJob, error) {
	r.Text = strings.TrimSpace(r.Text)
	if r.Text == "" {
		return nil, fmt.Errorf("falta el texto de la tarea")
	}
	if r.Kind == "" {
		r.Kind = KindPrompt
	}
	if r.Kind != KindPrompt && r.Kind != KindCommand {
		return nil, fmt.Errorf("tipo desconocido %q", r.Kind)
	}
	if r.Kind == KindCommand && r.Dir == "" {
		return nil, fmt.Errorf("un comando necesita carpeta")
	}
	if r.EveryMs > 0 && time.Duration(r.EveryMs)*time.Millisecond < MinEvery {
		return nil, fmt.Errorf("el intervalo mínimo es %s", MinEvery)
	}
	now := s.now()
	j := &BotJob{
		ID: newJobID(), Kind: r.Kind, Engine: r.Engine, SessionID: r.SessionID,
		Dir: r.Dir, Text: r.Text, Cron: strings.TrimSpace(r.Cron), EveryMs: r.EveryMs,
		CreatedAt: now.UnixMilli(),
	}
	if j.Recurring() && r.Times > 0 {
		j.Remaining = r.Times
	}
	switch {
	case r.AtMs > 0:
		j.NextAt = r.AtMs
	case j.Cron != "":
		spec, err := parseCron(j.Cron)
		if err != nil {
			return nil, err
		}
		j.NextAt = spec.next(now).UnixMilli()
	case j.EveryMs > 0:
		j.NextAt = now.UnixMilli()
	default:
		return nil, fmt.Errorf("di cuándo: --en, --a, --cada o --cron")
	}
	if j.NextAt <= 0 {
		return nil, fmt.Errorf("el cron no tiene próxima corrida")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs = append(s.jobs, j)
	s.saveLocked()
	cp := *j
	return &cp, nil
}

// Cancel ends a job; it reports false for an unknown or already ended job.
func (s *Store) Cancel(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, j := range s.jobs {
		if j.ID == id && j.EndedAt == 0 {
			s.end(j, "cancelada")
			s.saveLocked()
			return true
		}
	}
	return false
}

// Due marks the jobs whose time came as running and returns copies of them.
func (s *Store) Due() []BotJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var out []BotJob
	for _, j := range s.jobs {
		if j.EndedAt > 0 || j.Running || j.NextAt == 0 || j.NextAt > now.UnixMilli() {
			continue
		}
		j.Running = true
		j.Fires = append(j.Fires, Fire{At: now.UnixMilli()})
		if len(j.Fires) > keepFires {
			j.Fires = j.Fires[len(j.Fires)-keepFires:]
		}
		out = append(out, *j)
	}
	if len(out) > 0 {
		s.saveLocked()
	}
	return out
}

// Finish records the result of a run and plans the next one.
func (s *Store) Finish(id, result string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, j := range s.jobs {
		if j.ID != id {
			continue
		}
		j.Running = false
		if n := len(j.Fires); n > 0 {
			j.Fires[n-1].Result = clip(firstParagraph(result), resultMax)
		}
		s.advance(j)
		break
	}
	s.saveLocked()
}

// advance plans the run after the one that just happened, or ends the job.
func (s *Store) advance(j *BotJob) {
	if j.EndedAt > 0 {
		return
	}
	if !j.Recurring() {
		s.end(j, "hecha")
		return
	}
	if j.Remaining > 0 {
		j.Remaining--
		if j.Remaining == 0 {
			s.end(j, "hecha")
			return
		}
	}
	// Runs missed while this one ran or the service was down collapse into one.
	now := s.now().UnixMilli()
	next := j.following(time.UnixMilli(j.NextAt))
	for next != 0 && next <= now {
		next = j.following(time.UnixMilli(next))
	}
	if next == 0 {
		s.end(j, "hecha")
		return
	}
	j.NextAt = next
}

// List returns the jobs to show: active ones and the ones that ended less than
// EndedTTL ago. Older ended jobs are dropped from the file.
func (s *Store) List() []Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	keep := s.jobs[:0]
	var out []Job
	for _, j := range s.jobs {
		if j.EndedAt > 0 && now.Sub(time.UnixMilli(j.EndedAt)) > EndedTTL {
			continue
		}
		keep = append(keep, j)
		out = append(out, j.Timeline())
	}
	if len(keep) != len(s.jobs) {
		s.jobs = keep
		s.saveLocked()
	}
	sort.SliceStable(out, func(a, b int) bool { return firstOr(out[a].Upcoming) < firstOr(out[b].Upcoming) })
	return out
}

func (s *Store) end(j *BotJob, reason string) {
	j.EndedAt = s.now().UnixMilli()
	j.EndReason = reason
	j.NextAt = 0
}

func (s *Store) saveLocked() {
	if s.path == "" {
		return
	}
	raw, err := json.MarshalIndent(s.jobs, "", "  ")
	if err != nil {
		return
	}
	tmp := s.path + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, s.path)
	}
}
