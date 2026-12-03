package executor

import (
	"encoding/json"
	"sort"
	"strings"
	"sync"
)

// ProcInfo is one OS process started, directly or not, by an agy/claude run.
type ProcInfo struct {
	PID     int     `json:"pid"`
	PPID    int     `json:"ppid"`
	Cmd     string  `json:"cmd"`
	State   string  `json:"state"`
	CPU     float64 `json:"cpu"`
	RSSMB   float64 `json:"rss_mb"`
	Elapsed int64   `json:"elapsed"`
	Engine  string  `json:"engine,omitempty"`
	// Root marks the agy/claude CLI itself.
	Root bool `json:"root,omitempty"`
	// Orphan marks a process still alive after the run that started it ended
	// (a dev server, a watcher, a nohup job...).
	Orphan bool `json:"orphan,omitempty"`
}

type trackedProc struct {
	start  uint64
	engine string
}

// ProcTracker remembers every process seen under a running CLI, so the ones that
// outlive it stay visible and killable from the phone.
type ProcTracker struct {
	mu      sync.Mutex
	roots   map[int]string
	known   map[int]trackedProc
	prevCPU map[int]uint64
	prevAt  float64
}

// Procs tracks the processes of every agy/claude run of this bot.
var Procs = NewProcTracker()

func NewProcTracker() *ProcTracker {
	return &ProcTracker{
		roots:   make(map[int]string),
		known:   make(map[int]trackedProc),
		prevCPU: make(map[int]uint64),
	}
}

func (t *ProcTracker) AddRoot(pid int, engine string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.roots[pid] = engine
}

// RemoveRoot drops the CLI itself once it exited; its children stay tracked.
func (t *ProcTracker) RemoveRoot(pid int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.roots, pid)
	delete(t.known, pid)
}

// Snapshot lists the live processes, roots first, then by PID.
func (t *ProcTracker) Snapshot() []ProcInfo {
	t.mu.Lock()
	defer t.mu.Unlock()

	inTree := make(map[int]bool)
	for root, engine := range t.roots {
		for _, pid := range collectDescendants(root) {
			inTree[pid] = true
			if _, ok := t.known[pid]; ok {
				continue
			}
			if s, ok := readProcStat(pid); ok {
				t.known[pid] = trackedProc{start: s.start, engine: engine}
			}
		}
	}

	now, ok := systemUptimeTicks()
	if !ok {
		return nil
	}
	interval := now - t.prevAt
	nextCPU := make(map[int]uint64, len(t.known))
	var out []ProcInfo
	for pid, tp := range t.known {
		s, ok := readProcStat(pid)
		// A different start time means the PID was reused by an unrelated process.
		if !ok || s.start != tp.start || s.state == "Z" {
			delete(t.known, pid)
			continue
		}
		nextCPU[pid] = s.cpuTicks
		var cpu float64
		if prev, ok := t.prevCPU[pid]; ok && interval > 0 && s.cpuTicks >= prev {
			cpu = float64(s.cpuTicks-prev) / interval * 100
		}
		_, isRoot := t.roots[pid]
		out = append(out, ProcInfo{
			PID:     pid,
			PPID:    s.ppid,
			Cmd:     readCmdline(pid, s.comm),
			State:   s.state,
			CPU:     float64(int(cpu*10)) / 10,
			RSSMB:   float64(int(s.rssMB*10)) / 10,
			Elapsed: int64((now - float64(s.start)) / clockTicks),
			Engine:  tp.engine,
			Root:    isRoot,
			Orphan:  !inTree[pid],
		})
	}
	t.prevCPU = nextCPU
	t.prevAt = now

	sort.Slice(out, func(i, j int) bool {
		if out[i].Root != out[j].Root {
			return out[i].Root
		}
		return out[i].PID < out[j].PID
	})
	return out
}

// Kill ends pid and its descendants, but only when this tracker knows it:
// the phone must never be able to kill an arbitrary process of the PC.
func (t *ProcTracker) Kill(pid int) bool {
	t.mu.Lock()
	_, known := t.known[pid]
	t.mu.Unlock()
	if !known {
		return false
	}
	killPID(pid)
	return true
}

// Signature changes when the set of processes or their commands change,
// ignoring CPU and memory, so callers can skip sending identical lists.
func Signature(list []ProcInfo) string {
	var sb strings.Builder
	for _, p := range list {
		b, _ := json.Marshal([]any{p.PID, p.Cmd, p.Orphan, p.State == "T"})
		sb.Write(b)
	}
	return sb.String()
}
