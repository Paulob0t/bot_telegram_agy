//go:build windows

package executor

import (
	"os/exec"
	"strconv"
)

func configureProcessGroup(cmd *exec.Cmd) {}

func killProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	_ = exec.Command("taskkill", "/F", "/T", "/PID", strconv.Itoa(pid)).Run()
	_ = cmd.Process.Kill()
}

// Windows has no /proc: the process view stays empty there.
const clockTicks = 100

type procStat struct {
	ppid     int
	comm     string
	state    string
	cpuTicks uint64
	start    uint64
	rssMB    float64
}

func collectDescendants(rootPid int) []int        { return nil }
func listCLIProcesses() map[int]string            { return nil }
func readCwd(pid int) string                      { return "" }
func readProcStat(pid int) (procStat, bool)       { return procStat{}, false }
func readCmdline(pid int, fallback string) string { return fallback }
func systemUptimeTicks() (float64, bool)          { return 0, false }
func killPID(pid int) {
	_ = exec.Command("taskkill", "/F", "/T", "/PID", strconv.Itoa(pid)).Run()
}
