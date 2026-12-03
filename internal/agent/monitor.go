package agent

import (
	"context"
	"sync"
	"time"

	"agente-bot/internal/executor"
)

const (
	// EventTypeToolLog carries one tool call or its result (merged by Log.ID).
	EventTypeToolLog EventType = "tool_log"
	// EventTypeToolLogs carries the recent timeline to a client that just connected.
	EventTypeToolLogs EventType = "tool_logs"
	// EventTypeProcesses carries the live processes started by agy/claude.
	EventTypeProcesses EventType = "processes"

	procPollInterval = 1500 * time.Millisecond
	// procRefreshEvery resends an unchanged list so CPU and memory stay current.
	procRefreshEvery = 4
	toolLogKeep      = 300
)

// activityLog keeps the latest tool calls, results already merged in.
type activityLog struct {
	mu    sync.Mutex
	order []string
	byID  map[string]executor.ToolLog
}

func (a *activityLog) add(l executor.ToolLog) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.byID == nil {
		a.byID = make(map[string]executor.ToolLog)
	}
	prev, ok := a.byID[l.ID]
	if !ok {
		a.order = append(a.order, l.ID)
		if len(a.order) > toolLogKeep {
			delete(a.byID, a.order[0])
			a.order = a.order[1:]
		}
		a.byID[l.ID] = l
		return
	}
	a.byID[l.ID] = mergeToolLog(prev, l)
}

func (a *activityLog) list() []executor.ToolLog {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]executor.ToolLog, 0, len(a.order))
	for _, id := range a.order {
		out = append(out, a.byID[id])
	}
	return out
}

// mergeToolLog lays a result over its call: empty fields keep the call's value.
func mergeToolLog(base, upd executor.ToolLog) executor.ToolLog {
	if upd.Tool != "" {
		base.Tool = upd.Tool
	}
	if upd.Input != "" {
		base.Input = upd.Input
	}
	if upd.Output != "" {
		base.Output = upd.Output
	}
	if upd.Status != "" {
		base.Status = upd.Status
	}
	if upd.Parent != "" {
		base.Parent = upd.Parent
	}
	base.Background = base.Background || upd.Background
	return base
}

func (s *Service) emitToolLog(l executor.ToolLog, perReq func(Event)) {
	s.logs.add(l)
	s.broadcast(Event{Type: EventTypeToolLog, Log: &l, Engine: l.Engine}, perReq)
}

// RecentToolLogs is the timeline a client receives when it connects.
func (s *Service) RecentToolLogs() Event {
	return Event{Type: EventTypeToolLogs, Logs: s.logs.list(), Done: true}
}

// ProcessSnapshot is the last process list, for a client that just connected.
func (s *Service) ProcessSnapshot() Event {
	s.procMu.RLock()
	defer s.procMu.RUnlock()
	return Event{Type: EventTypeProcesses, Processes: s.procs, Done: true}
}

// ConnectSnapshot lists the non-empty timeline and process events for a new client.
func (s *Service) ConnectSnapshot() []Event {
	var out []Event
	if ev := s.RecentToolLogs(); len(ev.Logs) > 0 {
		out = append(out, ev)
	}
	if ev := s.ProcessSnapshot(); len(ev.Processes) > 0 {
		out = append(out, ev)
	}
	return out
}

// KillProcess ends a process started by agy/claude; others are refused.
func (s *Service) KillProcess(pid int) bool {
	return executor.Procs.Kill(pid)
}

// RunProcessMonitor polls the processes of every agy/claude run and broadcasts
// the list while it changes, including the ones that outlived their run.
func (s *Service) RunProcessMonitor(ctx context.Context) {
	ticker := time.NewTicker(procPollInterval)
	defer ticker.Stop()
	lastSig := ""
	tick := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		list := executor.Procs.Snapshot()
		sig := executor.Signature(list)
		tick++
		if sig == lastSig && (len(list) == 0 || tick%procRefreshEvery != 0) {
			continue
		}
		lastSig = sig
		s.procMu.Lock()
		s.procs = list
		s.procMu.Unlock()
		s.broadcast(Event{Type: EventTypeProcesses, Processes: list, Done: true}, nil)
	}
}
