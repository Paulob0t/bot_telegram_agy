package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"agente-bot/internal/executor"
)

func TestSleepDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{"sleep 1800": 30 * time.Minute, "sleep 30m": 30 * time.Minute, "sleep 1.5h": 90 * time.Minute} {
		if got, ok := sleepDuration(in); !ok || got != want {
			t.Fatalf("%q: %v %v", in, got, ok)
		}
	}
	for _, in := range []string{"sleep", "sleep abc", "sleepy 10", "sleep 5 && ls"} {
		if _, ok := sleepDuration(in); ok {
			t.Fatalf("aceptó %q", in)
		}
	}
}

func TestSleepTrackerFollowsAScript(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "push.sh"), []byte("#!/bin/bash\n# Sube una tarea cada 30 min\nsleep 1800\n"), 0o755)
	logPath := filepath.Join(dir, "push.log")
	_ = os.WriteFile(logPath, []byte("inicio\n"), 0o644)

	script := executor.ProcInfo{PID: 10, PPID: 1, Cmd: "bash ./push.sh", Engine: "claude", CWD: dir}
	now := time.Date(2026, 12, 3, 15, 12, 0, 0, time.Local)
	var tr sleepTracker

	// Polling loops are not timers.
	if jobs := tr.update([]executor.ProcInfo{script, {PID: 11, PPID: 10, Cmd: "sleep 60"}}, now); len(jobs) != 0 {
		t.Fatalf("sleep 60 no es un timer: %+v", jobs)
	}

	sleep1 := executor.ProcInfo{PID: 12, PPID: 10, Cmd: "sleep 1800", Elapsed: 60}
	jobs := tr.update([]executor.ProcInfo{script, sleep1}, now)
	if len(jobs) != 1 || jobs[0].ID != "sleep-10" || len(jobs[0].Upcoming) != 1 || !jobs[0].Cancelable {
		t.Fatalf("jobs %+v", jobs)
	}
	wake := now.Add(29 * time.Minute)
	if got := time.UnixMilli(jobs[0].Upcoming[0]); !got.Equal(wake) {
		t.Fatalf("despierta %v, esperaba %v", got, wake)
	}
	if jobs[0].Prompt != "Sube una tarea cada 30 min\n$ bash ./push.sh" {
		t.Fatalf("prompt %q", jobs[0].Prompt)
	}

	// It woke up and is pushing: a run, marked running.
	now = wake.Add(2 * time.Second)
	_ = os.WriteFile(logPath, []byte("inicio\nOK T01 backend development abc123\n"), 0o644)
	jobs = tr.update([]executor.ProcInfo{script}, now)
	if !jobs[0].Running || len(jobs[0].Fires) != 1 || jobs[0].Fires[0].Result != "OK T01 backend development abc123" {
		t.Fatalf("despierto %+v", jobs[0])
	}

	// Next sleep: one run only, next wake 30 min later.
	sleep2 := executor.ProcInfo{PID: 13, PPID: 10, Cmd: "sleep 1800"}
	jobs = tr.update([]executor.ProcInfo{script, sleep2}, now.Add(5*time.Second))
	if jobs[0].Running || len(jobs[0].Fires) != 1 || len(jobs[0].Upcoming) != 1 {
		t.Fatalf("segundo sleep %+v", jobs[0])
	}

	// The script ends: shown as ended, then gone.
	now = now.Add(time.Hour)
	jobs = tr.update(nil, now)
	if jobs[0].EndedAt == 0 || jobs[0].Cancelable || len(jobs[0].Fires) != 2 {
		t.Fatalf("terminado %+v", jobs[0])
	}
	if jobs = tr.update(nil, now.Add(31*time.Minute)); len(jobs) != 0 {
		t.Fatalf("seguía %+v", jobs)
	}
}
