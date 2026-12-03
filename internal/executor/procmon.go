package executor

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// ProcEndedTTL is how long a finished process stays listed, marked as ended.
const ProcEndedTTL = 2 * time.Minute

// Process sources.
const (
	// SourceApp marks a run the bot started for the phone.
	SourceApp = "app"
	// SourcePC marks a claude/agy session opened on the PC itself (a terminal).
	SourcePC = "pc"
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
	// Source says who started the run: SourceApp or SourcePC.
	Source string `json:"source,omitempty"`
	// Ended marks a process that already exited, kept for ProcEndedTTL.
	Ended bool `json:"ended,omitempty"`
	// EndedAgo is how many seconds ago an ended process exited.
	EndedAgo int64 `json:"ended_ago,omitempty"`
	// CWD is the process's working directory.
	CWD string `json:"cwd,omitempty"`
}

type trackedProc struct {
	start  uint64
	engine string
	source string
}

type endedProc struct {
	info ProcInfo
	at   time.Time
}

// ProcTracker remembers every process seen under a running CLI, so the ones that
// outlive it stay visible and killable from the phone.
type ProcTracker struct {
	mu      sync.Mutex
	roots   map[int]string
	known   map[int]trackedProc
	prevCPU map[int]uint64
	prevAt  float64
	last    map[int]ProcInfo
	ended   map[int]endedProc
	now     func() time.Time
	// discover also follows the claude/agy sessions opened on the PC, not only
	// the bot's own runs.
	discover bool
}

// Procs tracks the processes of every agy/claude run of this bot and the
// background work of the sessions opened on the PC.
var Procs = func() *ProcTracker {
	t := NewProcTracker()
	t.discover = true
	return t
}()

func NewProcTracker() *ProcTracker {
	return &ProcTracker{
		roots:   make(map[int]string),
		known:   make(map[int]trackedProc),
		prevCPU: make(map[int]uint64),
		last:    make(map[int]ProcInfo),
		ended:   make(map[int]endedProc),
		now:     time.Now,
	}
}

func (t *ProcTracker) AddRoot(pid int, engine string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.roots[pid] = engine
}

// RemoveRoot forgets the CLI as a root once it exited; it shows as ended for a
// while and its children stay tracked.
func (t *ProcTracker) RemoveRoot(pid int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.roots, pid)
}

// Snapshot lists the live processes, roots first, then by PID, followed by
// the ones that ended less than ProcEndedTTL ago.
func (t *ProcTracker) Snapshot() []ProcInfo {
	t.mu.Lock()
	defer t.mu.Unlock()

	inTree := make(map[int]bool)
	track := func(pid int, engine, source string) {
		inTree[pid] = true
		if _, ok := t.known[pid]; ok {
			return
		}
		if s, ok := readProcStat(pid); ok {
			t.known[pid] = trackedProc{start: s.start, engine: engine, source: source}
		}
	}
	for root, engine := range t.roots {
		for _, pid := range collectDescendants(root) {
			track(pid, engine, SourceApp)
		}
	}
	if t.discover {
		// A PC session is idle most of the time: only what it started is listed,
		// never the CLI itself, which also stays out of Kill's reach.
		for root, engine := range t.pcSessions(inTree) {
			for _, pid := range collectDescendants(root) {
				if pid != root {
					track(pid, engine, SourcePC)
				}
			}
		}
	}

	now, ok := systemUptimeTicks()
	if !ok {
		return nil
	}
	wall := t.now()
	interval := now - t.prevAt
	nextCPU := make(map[int]uint64, len(t.known))
	var out []ProcInfo
	for pid, tp := range t.known {
		s, ok := readProcStat(pid)
		// A different start time means the PID was reused by an unrelated process.
		if !ok || s.start != tp.start || s.state == "Z" {
			delete(t.known, pid)
			if info, ok := t.last[pid]; ok {
				info.CPU, info.State = 0, "X"
				t.ended[pid] = endedProc{info: info, at: wall}
				delete(t.last, pid)
			}
			continue
		}
		nextCPU[pid] = s.cpuTicks
		var cpu float64
		if prev, ok := t.prevCPU[pid]; ok && interval > 0 && s.cpuTicks >= prev {
			cpu = float64(s.cpuTicks-prev) / interval * 100
		}
		_, isRoot := t.roots[pid]
		info := ProcInfo{
			PID:     pid,
			PPID:    s.ppid,
			Cmd:     shortCmd(readCmdline(pid, s.comm)),
			State:   s.state,
			CPU:     float64(int(cpu*10)) / 10,
			RSSMB:   float64(int(s.rssMB*10)) / 10,
			Elapsed: int64((now - float64(s.start)) / clockTicks),
			Engine:  tp.engine,
			Root:    isRoot,
			Orphan:  !inTree[pid],
			Source:  tp.source,
			CWD:     readCwd(pid),
		}
		t.last[pid] = info
		out = append(out, info)
	}
	t.prevCPU = nextCPU
	t.prevAt = now

	sort.Slice(out, func(i, j int) bool {
		if out[i].Root != out[j].Root {
			return out[i].Root
		}
		return out[i].PID < out[j].PID
	})

	var gone []ProcInfo
	for pid, e := range t.ended {
		age := wall.Sub(e.at)
		// A live process with the same PID replaces its ended namesake.
		if _, alive := t.known[pid]; alive || age > ProcEndedTTL {
			delete(t.ended, pid)
			continue
		}
		info := e.info
		info.Ended = true
		info.EndedAgo = int64(age / time.Second)
		gone = append(gone, info)
	}
	sort.Slice(gone, func(i, j int) bool { return gone[i].EndedAgo < gone[j].EndedAgo })
	return append(out, gone...)
}

// claudeShellEval matches the command inside the wrapper Claude Code runs each
// Bash call in: bash -c 'source …/shell-snapshots/… && eval '<command>' …'.
var claudeShellEval = regexp.MustCompile(`eval '((?:[^']|'\\'')*)'`)

// prettyCmd shows only the command Claude ran, without its shell wrapper.
func prettyCmd(cmd string) string {
	if !strings.Contains(cmd, "/shell-snapshots/") {
		return cmd
	}
	m := claudeShellEval.FindStringSubmatch(cmd)
	if m == nil {
		return cmd
	}
	return strings.TrimSpace(strings.ReplaceAll(m[1], `'\''`, "'"))
}

const procCmdMax = 400

func shortCmd(cmd string) string {
	cmd = prettyCmd(cmd)
	if r := []rune(cmd); len(r) > procCmdMax {
		cmd = string(r[:procCmdMax-1]) + "…"
	}
	return cmd
}

// pcSessions finds the claude/agy CLIs of this user that the bot did not start,
// keeping only the outermost one of each tree.
func (t *ProcTracker) pcSessions(botTree map[int]bool) map[int]string {
	clis := listCLIProcesses()
	out := make(map[int]string)
	for pid, engine := range clis {
		if botTree[pid] {
			continue
		}
		nested := false
		cur := pid
		for depth := 0; depth < 64 && !nested; depth++ {
			s, ok := readProcStat(cur)
			if !ok || s.ppid <= 1 {
				break
			}
			cur = s.ppid
			_, isCLI := clis[cur]
			_, isRoot := t.roots[cur]
			nested = isCLI || isRoot || botTree[cur]
		}
		if !nested {
			out[pid] = engine
		}
	}
	return out
}

// Kill ends pid and its descendants, but only when this tracker knows it:
// the phone must never be able to kill an arbitrary process of the PC.
func (t *ProcTracker) Kill(pid int) bool {
	t.mu.Lock()
	tp, known := t.known[pid]
	t.mu.Unlock()
	if !known {
		return false
	}
	// The PID may have been reused since the last snapshot.
	if s, ok := readProcStat(pid); !ok || s.start != tp.start {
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
		b, _ := json.Marshal([]any{p.PID, p.Cmd, p.Orphan, p.State == "T", p.Ended})
		sb.Write(b)
	}
	return sb.String()
}
