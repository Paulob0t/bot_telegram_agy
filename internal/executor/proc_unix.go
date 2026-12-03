//go:build !windows

package executor

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// collectDescendants recorre /proc/<pid>/task/*/children recursivamente para encontrar
// todos los hijos/nietos aunque hayan creado su propio Process Group (ej. npm, pip, bun).
func collectDescendants(rootPid int) []int {
	visited := make(map[int]bool)
	var order []int

	var walk func(pid int)
	walk = func(pid int) {
		if pid <= 1 || visited[pid] {
			return
		}
		visited[pid] = true
		pattern := filepath.Join("/proc", strconv.Itoa(pid), "task", "*", "children")
		matches, _ := filepath.Glob(pattern)
		for _, m := range matches {
			raw, err := os.ReadFile(m)
			if err != nil {
				continue
			}
			for _, field := range strings.Fields(string(raw)) {
				if childPid, err := strconv.Atoi(field); err == nil && childPid > 1 {
					walk(childPid)
				}
			}
		}
		order = append(order, pid)
	}

	walk(rootPid)
	return order
}

func killProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	rootPid := cmd.Process.Pid

	// 1. Recolectar todo el árbol de descendientes desde /proc antes de matar al padre
	descendants := collectDescendants(rootPid)

	// 2. Matar cada descendiente y su propio process group (de hojas a raíz)
	for _, pid := range descendants {
		if pgid, err := syscall.Getpgid(pid); err == nil && pgid > 1 {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		}
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}

	// 3. Asegurar kill del grupo raíz y proceso padre
	if pgid, err := syscall.Getpgid(rootPid); err == nil && pgid > 1 {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
	_ = cmd.Process.Kill()
}

// clockTicks is USER_HZ, the unit of /proc/<pid>/stat times; 100 on Linux.
const clockTicks = 100

type procStat struct {
	ppid     int
	comm     string
	state    string
	cpuTicks uint64
	start    uint64
	rssMB    float64
}

func readProcStat(pid int) (procStat, bool) {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return procStat{}, false
	}
	s := string(raw)
	// comm sits between parentheses and may itself contain spaces or ')'.
	open, end := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if open < 0 || end < open {
		return procStat{}, false
	}
	f := strings.Fields(s[end+1:])
	if len(f) < 22 {
		return procStat{}, false
	}
	num := func(i int) uint64 {
		n, _ := strconv.ParseUint(f[i], 10, 64)
		return n
	}
	ppid, _ := strconv.Atoi(f[1])
	return procStat{
		ppid:     ppid,
		comm:     s[open+1 : end],
		state:    f[0],
		cpuTicks: num(11) + num(12),
		start:    num(19),
		rssMB:    float64(num(21)*uint64(os.Getpagesize())) / (1 << 20),
	}, true
}

func readCmdline(pid int, fallback string) string {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil || len(raw) == 0 {
		return "[" + fallback + "]"
	}
	return strings.TrimSpace(strings.ReplaceAll(string(raw), "\x00", " "))
}

func systemUptimeTicks() (float64, bool) {
	raw, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(raw))
	if len(f) == 0 {
		return 0, false
	}
	secs, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0, false
	}
	return secs * clockTicks, true
}

// killPID ends pid and everything below it, leaves first.
func killPID(pid int) {
	for _, p := range collectDescendants(pid) {
		_ = syscall.Kill(p, syscall.SIGKILL)
	}
}

// cliEngines maps the process names of the agent CLIs to their engine.
var cliEngines = map[string]string{"claude": "claude", "agy": "agy"}

// listCLIProcesses finds this user's running claude/agy CLIs by process name.
func listCLIProcesses() map[int]string {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	uid := uint32(os.Getuid())
	out := make(map[int]string)
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 1 {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "comm"))
		if err != nil {
			continue
		}
		engine, ok := cliEngines[strings.TrimSpace(string(raw))]
		if !ok {
			continue
		}
		info, err := os.Stat(filepath.Join("/proc", e.Name()))
		if err != nil {
			continue
		}
		if st, ok := info.Sys().(*syscall.Stat_t); !ok || st.Uid != uid {
			continue
		}
		out[pid] = engine
	}
	return out
}

func readCwd(pid int) string {
	p, _ := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "cwd"))
	return p
}
