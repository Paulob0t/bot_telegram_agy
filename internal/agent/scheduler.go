package agent

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"agente-bot/internal/executor"
	"agente-bot/internal/schedules"
	"agente-bot/internal/state"
)

const (
	schedulerTick = 10 * time.Second
	// commandJobTimeout bounds a scheduled shell command.
	commandJobTimeout = 30 * time.Minute
	commandOutputMax  = 64 << 10
)

// SessionStateFunc returns the state of an app chat (project, engine, conversation).
type SessionStateFunc func(sid string) *state.BotSessionState

type scheduler struct {
	store    *schedules.Store
	getState SessionStateFunc

	// bg counts the scheduled prompt runs going on per chat, so the hub worker
	// forwards their events: nobody on the phone asked for them.
	bgMu sync.Mutex
	bg   map[string]int

	// Merged list of Claude session jobs and bot jobs, and its signature.
	listMu  sync.Mutex
	scanner *schedules.Scanner
	lastSig string
	sleeps  sleepTracker
}

// EnableScheduler turns on the bot's own scheduler (agente-bot programar),
// whose jobs live in path and survive restarts.
func (s *Service) EnableScheduler(path string, getState SessionStateFunc) {
	s.sched = &scheduler{
		store:    schedules.OpenStore(path),
		getState: getState,
		bg:       make(map[string]int),
		scanner:  schedules.NewScanner(""),
	}
}

// AddJob schedules a task; the scheduler must be enabled.
func (s *Service) AddJob(r schedules.NewJobRequest) (*schedules.BotJob, error) {
	if s.sched == nil {
		return nil, fmt.Errorf("el programador no está activo")
	}
	j, err := s.sched.store.Add(r)
	if err == nil {
		s.refreshSchedules(true)
	}
	return j, err
}

// CancelJob cancels a bot job, or kills a sleeping script; false for an
// unknown or ended one.
func (s *Service) CancelJob(id string) bool {
	id = strings.TrimSpace(id)
	if pid, err := strconv.Atoi(strings.TrimPrefix(id, sleepIDPrefix)); err == nil && strings.HasPrefix(id, sleepIDPrefix) {
		if !executor.Procs.Kill(pid) {
			return false
		}
		s.refreshSchedules(false)
		return true
	}
	if s.sched == nil || !s.sched.store.Cancel(id) {
		return false
	}
	s.refreshSchedules(true)
	return true
}

// ListJobs is the merged schedule list.
func (s *Service) ListJobs() []schedules.Job {
	s.procMu.RLock()
	defer s.procMu.RUnlock()
	return s.scheds
}

// refreshSchedules rescans the Claude sessions (when scan is true or on the
// periodic pass) and the bot jobs, and broadcasts the list when it changed.
func (s *Service) refreshSchedules(scan bool) {
	var claudeJobs []schedules.Job
	var botJobs []schedules.Job
	sc := s.sched
	if sc == nil {
		return
	}
	sc.listMu.Lock()
	defer sc.listMu.Unlock()
	if scan {
		claudeJobs = sc.scanner.Scan()
	} else {
		for _, j := range s.ListJobs() {
			if j.Source == schedules.SourceClaude {
				claudeJobs = append(claudeJobs, j)
			}
		}
	}
	botJobs = sc.store.List()
	s.procMu.RLock()
	procs := s.procs
	s.procMu.RUnlock()
	jobs := append(botJobs, sc.sleeps.update(procs, time.Now())...)
	jobs = append(jobs, claudeJobs...)
	sig := schedules.Signature(jobs)
	if sig == sc.lastSig {
		return
	}
	sc.lastSig = sig
	s.procMu.Lock()
	s.scheds = jobs
	s.procMu.Unlock()
	s.broadcast(Event{Type: EventTypeSchedules, Schedules: jobs, Done: true}, nil)
}

// IsBackgroundEvent reports whether ev belongs to a scheduled run, which no
// phone request is waiting on.
func (s *Service) IsBackgroundEvent(ev Event) bool {
	sc := s.sched
	if sc == nil {
		return false
	}
	sc.bgMu.Lock()
	defer sc.bgMu.Unlock()
	if len(sc.bg) == 0 {
		return false
	}
	if ev.SessionID != "" {
		return sc.bg[ev.SessionID] > 0
	}
	switch ev.Type {
	case EventTypeState, EventTypeAgentStatus, EventTypeToolLog:
		return true
	}
	return false
}

// RunScheduler starts the jobs whose time came, until ctx ends.
func (s *Service) RunScheduler(ctx context.Context) {
	if s.sched == nil {
		return
	}
	ticker := time.NewTicker(schedulerTick)
	defer ticker.Stop()
	for {
		due := s.sched.store.Due()
		for _, j := range due {
			go s.runJob(ctx, j)
		}
		if len(due) == 0 {
			// Ended jobs leave the list after EndedTTL even when nothing runs.
			s.refreshSchedules(false)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) runJob(ctx context.Context, j schedules.BotJob) {
	s.refreshSchedules(false)
	var result string
	switch j.Kind {
	case schedules.KindCommand:
		result = s.runCommandJob(ctx, j)
	default:
		result = s.runPromptJob(ctx, j)
	}
	if ctx.Err() != nil {
		// The service is stopping: OpenStore marks the run interrupted on start.
		return
	}
	s.sched.store.Finish(j.ID, result)
	s.refreshSchedules(false)
	s.EmitExternalNotification("Programada · "+filepath.Base(j.Dir), firstLine(result))
}

func (s *Service) runPromptJob(ctx context.Context, j schedules.BotJob) string {
	var st *state.BotSessionState
	if s.sched.getState != nil {
		st = s.sched.getState(j.SessionID)
	}
	if st == nil {
		st = s.st
	}
	sid := j.SessionID
	if sid == "" {
		sid = "default"
	}
	sc := s.sched
	sc.bgMu.Lock()
	sc.bg[sid]++
	sc.bgMu.Unlock()
	defer func() {
		sc.bgMu.Lock()
		if sc.bg[sid]--; sc.bg[sid] <= 0 {
			delete(sc.bg, sid)
		}
		sc.bgMu.Unlock()
	}()

	prompt := fmt.Sprintf("[Tarea programada %s · %s]\n%s", j.ID, (&j).Human(), j.Text)
	out, err := s.ExecuteWithState(ctx, st, Request{Text: prompt, SessionID: sid, Source: "mobile"}, nil)
	if err != nil {
		return "Falló: " + err.Error()
	}
	if strings.TrimSpace(out) == "" {
		return "Corrió sin respuesta"
	}
	return out
}

func (s *Service) runCommandJob(ctx context.Context, j schedules.BotJob) string {
	ctx, cancel := context.WithTimeout(ctx, commandJobTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-lc", j.Text)
	cmd.Dir = j.Dir
	var out bytes.Buffer
	cmd.Stdout = &limitedWriter{buf: &out, max: commandOutputMax}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return "No arrancó: " + err.Error()
	}
	engine := j.Engine
	if engine == "" {
		engine = "agy"
	}
	executor.Procs.AddRoot(cmd.Process.Pid, engine)
	err := cmd.Wait()
	executor.Procs.RemoveRoot(cmd.Process.Pid)
	tail := lastLines(out.String(), 6)
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		return fmt.Sprintf("Se pasó de %s y se detuvo\n%s", commandJobTimeout, tail)
	case err != nil:
		return fmt.Sprintf("Falló (%v)\n%s", err, tail)
	}
	if tail == "" {
		// Scripts that write to their own log print nothing: show the log instead.
		if line := lastLogLine(j.Dir); line != "" {
			return "OK · " + line
		}
		return "OK"
	}
	return "OK · " + tail
}

type limitedWriter struct {
	buf *bytes.Buffer
	max int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if over := w.buf.Len() + len(p) - w.max; over > 0 {
		// Keep the end: errors usually sit there.
		rest := append(w.buf.Bytes()[min(over, w.buf.Len()):], p...)
		if len(rest) > w.max {
			rest = rest[len(rest)-w.max:]
		}
		w.buf.Reset()
		w.buf.Write(rest)
		return len(p), nil
	}
	return w.buf.Write(p)
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i > 0 {
		s = s[:i]
	}
	if r := []rune(s); len(r) > 200 {
		s = string(r[:199]) + "…"
	}
	return s
}
