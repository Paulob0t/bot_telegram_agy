package executor

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestProcTrackerSeesChildrenAndKeepsOrphans(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 30 & sleep 30")
	configureProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer killProcessTree(cmd)

	tr := NewProcTracker()
	tr.AddRoot(cmd.Process.Pid, "claude")
	var list []ProcInfo
	for i := 0; i < 20; i++ {
		if list = tr.Snapshot(); len(list) >= 3 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(list) < 3 || !list[0].Root || list[0].PID != cmd.Process.Pid {
		t.Fatalf("esperaba raíz sh y dos sleep, got %+v", list)
	}
	for _, p := range list[1:] {
		if !strings.HasPrefix(p.Cmd, "sleep") || p.Engine != "claude" || p.Orphan {
			t.Fatalf("hijo inesperado %+v", p)
		}
	}

	// No longer a root: the whole tree stays listed, as orphans.
	tr.RemoveRoot(cmd.Process.Pid)
	list = tr.Snapshot()
	if len(list) != 3 || !list[0].Orphan || !list[2].Orphan {
		t.Fatalf("esperaba 3 huérfanos, got %+v", list)
	}

	if tr.Kill(1) {
		t.Fatal("Kill debe rechazar un PID no rastreado")
	}
	if !tr.Kill(list[0].PID) {
		t.Fatal("Kill debe aceptar un PID rastreado")
	}
}

func TestClaudeToolLogs(t *testing.T) {
	blk := map[string]any{"id": "toolu_1", "type": "tool_use"}
	input := map[string]any{"command": "npm run dev", "run_in_background": true}
	ev := map[string]any{"parent_tool_use_id": "toolu_task"}
	l := claudeToolUseLog(blk, "Bash", input, ev)
	if l.ID != "toolu_1" || l.Input != "npm run dev" || !l.Background || l.Parent != "toolu_task" || l.Status != LogRunning {
		t.Fatalf("tool_use mal leído: %+v", l)
	}

	res := claudeToolResultLogs(map[string]any{
		"type": "user",
		"message": map[string]any{"content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "is_error": true,
				"content": []any{map[string]any{"type": "text", "text": "boom"}}},
		}},
	})
	if len(res) != 1 || res[0].Status != LogError || res[0].Output != "boom" {
		t.Fatalf("tool_result mal leído: %+v", res)
	}
}

func TestAgyTranscriptLog(t *testing.T) {
	l, ok := agyTranscriptLog(map[string]any{
		"step_index": "4", "type": "GENERIC", "status": "DONE",
		"content": "Created At: x\nCompleted At: y\nCommand exited with code 2.\n\nCommand output:\nhola",
	})
	if !ok || l.ID != "agy-4" || l.Tool != "Comando · exit 2" || strings.Contains(l.Output, "Created At") {
		t.Fatalf("GENERIC mal leído: %+v", l)
	}
	if _, ok := agyTranscriptLog(map[string]any{"type": "PLANNER_RESPONSE"}); ok {
		t.Fatal("PLANNER_RESPONSE no va al timeline")
	}
}

func TestClipKeepsHeadAndTail(t *testing.T) {
	s := strings.Repeat("a", 50) + strings.Repeat("z", 50)
	c := clip(s, 30)
	if !strings.HasPrefix(c, "aaaaaaaaaa") || !strings.HasSuffix(c, "zzzzzzzzzz") {
		t.Fatalf("clip: %q", c)
	}
}

func TestPrettyCmdStripsClaudeWrapper(t *testing.T) {
	raw := `/usr/bin/bash -c source /home/u/.claude/shell-snapshots/snapshot-bash-1.sh 2>/dev/null || true && eval 'cd /p; echo '\''hola'\''; cloud-sql-proxy x --port 5432' < /dev/null && pwd -P >| /tmp/claude-0ac9-cwd`
	if got := prettyCmd(raw); got != `cd /p; echo 'hola'; cloud-sql-proxy x --port 5432` {
		t.Fatalf("got %q", got)
	}
	if got := prettyCmd("sleep 30"); got != "sleep 30" {
		t.Fatalf("got %q", got)
	}
}

func TestEndedProcessStaysForTTL(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	tr := NewProcTracker()
	now := time.Now()
	tr.now = func() time.Time { return now }
	tr.AddRoot(cmd.Process.Pid, "claude")
	if list := tr.Snapshot(); len(list) != 1 || list[0].Ended {
		t.Fatalf("vivo: %+v", list)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	tr.RemoveRoot(cmd.Process.Pid)
	list := tr.Snapshot()
	if len(list) != 1 || !list[0].Ended || list[0].PID != cmd.Process.Pid {
		t.Fatalf("terminado: %+v", list)
	}
	if tr.Kill(cmd.Process.Pid) {
		t.Fatal("Kill aceptó un proceso terminado")
	}
	now = now.Add(ProcEndedTTL + time.Second)
	if list := tr.Snapshot(); len(list) != 0 {
		t.Fatalf("seguía tras el TTL: %+v", list)
	}
}
