package agent

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"agente-bot/internal/executor"
	"agente-bot/internal/schedules"
)

// Agents often schedule work as a script that loops over "sleep N" (push a
// commit every 30 min...). Such a script is no cron, but it is a timer: each
// "sleep" of more than a minute inside an agy/claude tree is shown on the
// timeline, with its wake-up time and the runs seen so far.

// SourceScript marks a timer found as a sleeping script.
const SourceScript = "script"

const (
	// sleepTimerMin skips polling loops (sleep 5, sleep 60).
	sleepTimerMin = 61 * time.Second
	sleepIDPrefix = "sleep-"
)

var sleepCmd = regexp.MustCompile(`^sleep\s+([0-9.]+)([smhd]?)$`)

// sleepDuration parses the argument of a "sleep" command line.
func sleepDuration(cmd string) (time.Duration, bool) {
	m := sleepCmd.FindStringSubmatch(strings.TrimSpace(cmd))
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	unit := map[string]time.Duration{"": time.Second, "s": time.Second, "m": time.Minute, "h": time.Hour, "d": 24 * time.Hour}[m[2]]
	return time.Duration(n * float64(unit)), true
}

type sleepTimer struct {
	parent   int
	engine   string
	cwd      string
	script   string
	about    string
	sleepPID int
	sleepFor time.Duration
	wakeAt   time.Time
	fires    []schedules.Fire
	running  bool
	endedAt  time.Time
}

type sleepTracker struct {
	mu       sync.Mutex
	byParent map[int]*sleepTimer
}

// update follows the sleeping scripts in procs and returns them as timeline jobs.
func (t *sleepTracker) update(procs []executor.ProcInfo, now time.Time) []schedules.Job {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.byParent == nil {
		t.byParent = make(map[int]*sleepTimer)
	}
	live := make(map[int]executor.ProcInfo, len(procs))
	for _, p := range procs {
		if !p.Ended {
			live[p.PID] = p
		}
	}
	seen := make(map[int]bool)
	for _, p := range live {
		d, ok := sleepDuration(p.Cmd)
		if !ok || d < sleepTimerMin {
			continue
		}
		parent, ok := live[p.PPID]
		if !ok {
			continue
		}
		seen[p.PPID] = true
		tm := t.byParent[p.PPID]
		if tm == nil {
			tm = &sleepTimer{parent: p.PPID, engine: parent.Engine, cwd: parent.CWD, script: parent.Cmd}
			tm.about = scriptAbout(parent.Cmd, parent.CWD)
			t.byParent[p.PPID] = tm
		}
		if tm.sleepPID != p.PID {
			if tm.sleepPID != 0 {
				tm.addFire(tm.wakeAt)
			}
			tm.sleepPID = p.PID
			tm.sleepFor = d
			tm.wakeAt = now.Add(-time.Duration(p.Elapsed)*time.Second + d)
		}
		tm.running = false
	}
	for pid, tm := range t.byParent {
		if seen[pid] || !tm.endedAt.IsZero() {
			continue
		}
		if _, alive := live[pid]; alive {
			// Awake between two sleeps: doing its work right now.
			if !tm.running && !now.Before(tm.wakeAt.Add(-5*time.Second)) {
				tm.running = true
				tm.addFire(tm.wakeAt)
				tm.sleepPID = 0
			}
			continue
		}
		if tm.sleepPID != 0 && !now.Before(tm.wakeAt) {
			tm.addFire(tm.wakeAt)
		}
		tm.running = false
		tm.endedAt = now
	}

	var out []schedules.Job
	for pid, tm := range t.byParent {
		if !tm.endedAt.IsZero() && now.Sub(tm.endedAt) > schedules.EndedTTL {
			delete(t.byParent, pid)
			continue
		}
		if n := len(tm.fires); n > 0 {
			// The script's own log tells what the last run did.
			if line := lastLogLine(tm.cwd); line != "" {
				tm.fires[n-1].Result = line
			}
		}
		out = append(out, tm.job())
	}
	sort.Slice(out, func(a, b int) bool { return out[a].ID < out[b].ID })
	return out
}

// projectName names a hidden working folder after its parent ("Stover/.push-nomina").
func projectName(dir string) string {
	base := filepath.Base(dir)
	if strings.HasPrefix(base, ".") {
		return filepath.Base(filepath.Dir(dir)) + "/" + base
	}
	return base
}

func humanWait(d time.Duration) string {
	switch {
	case d >= time.Hour && d%time.Hour == 0:
		return strconv.Itoa(int(d/time.Hour)) + " h"
	case d%time.Minute == 0:
		return strconv.Itoa(int(d/time.Minute)) + " min"
	}
	return d.Round(time.Second).String()
}

func (tm *sleepTimer) addFire(at time.Time) {
	if n := len(tm.fires); n > 0 && tm.fires[n-1].At == at.UnixMilli() {
		return
	}
	tm.fires = append(tm.fires, schedules.Fire{At: at.UnixMilli()})
	if len(tm.fires) > 12 {
		tm.fires = tm.fires[len(tm.fires)-12:]
	}
}

func (tm *sleepTimer) job() schedules.Job {
	j := schedules.Job{
		ID:         sleepIDPrefix + strconv.Itoa(tm.parent),
		Engine:     tm.engine,
		Source:     SourceScript,
		Kind:       "script",
		Project:    projectName(tm.cwd),
		Human:      "Script · despierta cada " + humanWait(tm.sleepFor),
		Prompt:     tm.script,
		Recurring:  true,
		Fires:      append([]schedules.Fire(nil), tm.fires...),
		Running:    tm.running,
		Cancelable: tm.endedAt.IsZero(),
	}
	if tm.about != "" {
		j.Prompt = tm.about + "\n$ " + tm.script
	}
	if !tm.endedAt.IsZero() {
		j.EndedAt = tm.endedAt.UnixMilli()
	} else if !tm.running && tm.sleepPID != 0 {
		j.Upcoming = []int64{tm.wakeAt.UnixMilli()}
	}
	return j
}

// scriptAbout returns the first comment of the script a shell runs, which
// usually says what it does.
func scriptAbout(cmd, cwd string) string {
	f := strings.Fields(cmd)
	var path string
	for _, a := range f {
		if strings.HasSuffix(a, ".sh") || strings.HasPrefix(a, "./") {
			path = a
			break
		}
	}
	if path == "" {
		return ""
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	fh, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer fh.Close()
	sc := bufio.NewScanner(fh)
	for i := 0; sc.Scan() && i < 10; i++ {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "#!") || line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			return strings.TrimSpace(strings.TrimLeft(line, "#"))
		}
		return ""
	}
	return ""
}

// lastLogLine returns the last line of the newest *.log in dir, if one was
// written in the last day.
func lastLogLine(dir string) string {
	if dir == "" {
		return ""
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "*.log"))
	var newest string
	var newestAt time.Time
	for _, m := range matches {
		if st, err := os.Stat(m); err == nil && st.ModTime().After(newestAt) {
			newest, newestAt = m, st.ModTime()
		}
	}
	if newest == "" || time.Since(newestAt) > 24*time.Hour {
		return ""
	}
	raw, err := os.ReadFile(newest)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	if r := []rune(last); len(r) > 300 {
		last = string(r[:299]) + "…"
	}
	return last
}
