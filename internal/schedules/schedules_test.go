package schedules

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCronNextAndPrev(t *testing.T) {
	c, err := parseCron("37 * * * *")
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 3, 10, 40, 0, 0, time.Local)
	if got := c.next(base); got.Hour() != 11 || got.Minute() != 37 {
		t.Fatalf("next %v", got)
	}
	if got := c.prev(base); got.Hour() != 10 || got.Minute() != 37 {
		t.Fatalf("prev %v", got)
	}
	w, _ := parseCron("*/15 9-18 * * 1-5")
	sat := time.Date(2026, 12, 5, 12, 0, 0, 0, time.Local) // sábado
	if got := w.next(sat); got.Weekday() != time.Monday || got.Hour() != 9 || got.Minute() != 0 {
		t.Fatalf("laboral %v", got)
	}
	for _, bad := range []string{"", "* * * *", "61 * * * *", "*/0 * * * *"} {
		if _, err := parseCron(bad); err == nil {
			t.Fatalf("aceptó %q", bad)
		}
	}
}

func line(t *testing.T, v map[string]any) string {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func TestScanFollowsJobsOfLiveSessions(t *testing.T) {
	dir := t.TempDir()
	start, ok := procStart(os.Getpid())
	if !ok {
		t.Skip("sin /proc")
	}
	cwd := "/tmp/demo proj"
	sid := "sess-1"
	_ = os.MkdirAll(filepath.Join(dir, "sessions"), 0o755)
	sess := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"cwd":%q,"procStart":%q}`, os.Getpid(), sid, cwd, start)
	_ = os.WriteFile(filepath.Join(dir, "sessions", "1.json"), []byte(sess), 0o644)
	// A dead session is ignored.
	_ = os.WriteFile(filepath.Join(dir, "sessions", "2.json"), []byte(`{"pid":999999999,"sessionId":"x","cwd":"/x"}`), 0o644)

	proj := filepath.Join(dir, "projects", "-tmp-demo-proj")
	_ = os.MkdirAll(proj, 0o755)
	path := filepath.Join(proj, sid+".jsonl")
	prompt := "Sube el commit de la tanda siguiente"
	created := time.Date(2026, 12, 3, 9, 36, 50, 0, time.Local)
	firstAt := time.Date(2026, 12, 3, 10, 0, 45, 0, time.Local) // slot 9:37 + 23m45s

	var sb strings.Builder
	sb.WriteString(line(t, map[string]any{"type": "assistant", "timestamp": created.Format(time.RFC3339Nano),
		"message": map[string]any{"content": []any{map[string]any{"type": "tool_use", "id": "tu1", "name": "CronCreate",
			"input": map[string]any{"cron": "37 * * * *", "prompt": prompt, "recurring": true}}}}}))
	sb.WriteString(line(t, map[string]any{"type": "user", "timestamp": created.Format(time.RFC3339Nano),
		"message":       map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tu1", "content": "Scheduled"}}},
		"toolUseResult": map[string]any{"id": "job1", "humanSchedule": "Every hour at :37", "recurring": true, "nextFireAt": float64(firstAt.UnixMilli()), "maxAgeMs": 2592000000}}))
	_ = os.WriteFile(path, []byte(sb.String()), 0o644)

	s := NewScanner(dir)
	now := created.Add(time.Minute)
	s.now = func() time.Time { return now }
	jobs := s.Scan()
	if len(jobs) != 1 || jobs[0].ID != "job1" || jobs[0].Project != "demo proj" || len(jobs[0].Upcoming) != 3 {
		t.Fatalf("jobs %+v", jobs)
	}
	if got := time.UnixMilli(jobs[0].Upcoming[0]); !got.Equal(firstAt.Truncate(time.Second)) {
		t.Fatalf("primera corrida %v, esperaba %v", got, firstAt)
	}

	// It fires, the session answers with the hash, then the job is deleted.
	fired := firstAt.Add(time.Second)
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(line(t, map[string]any{"type": "user", "isMeta": true, "timestamp": fired.Format(time.RFC3339Nano),
		"message": map[string]any{"content": prompt}}))
	_, _ = f.WriteString(line(t, map[string]any{"type": "assistant", "timestamp": fired.Format(time.RFC3339Nano),
		"message": map[string]any{"content": []any{map[string]any{"type": "text", "text": "Tanda 1 subida: abc1234"}}}}))
	f.Close()
	now = fired.Add(time.Minute)
	jobs = s.Scan()
	if len(jobs) != 1 || len(jobs[0].Fires) != 1 || jobs[0].Fires[0].Result != "Tanda 1 subida: abc1234" {
		t.Fatalf("disparo %+v", jobs)
	}
	next := time.UnixMilli(jobs[0].Upcoming[0])
	if next.Hour() != 11 || next.Minute() != 0 {
		t.Fatalf("siguiente %v", next)
	}

	f, _ = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(line(t, map[string]any{"type": "assistant",
		"message": map[string]any{"content": []any{map[string]any{"type": "tool_use", "id": "tu2", "name": "CronDelete", "input": map[string]any{"id": "job1"}}}}}))
	_, _ = f.WriteString(line(t, map[string]any{"type": "user", "timestamp": now.Format(time.RFC3339Nano),
		"message":       map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tu2", "content": "Cancelled job job1."}}},
		"toolUseResult": map[string]any{"id": "job1"}}))
	f.Close()
	if jobs = s.Scan(); len(jobs) != 1 || jobs[0].EndedAt == 0 || len(jobs[0].Upcoming) != 0 {
		t.Fatalf("tras CronDelete debe quedar como terminada: %+v", jobs)
	}
	now = now.Add(EndedTTL + time.Minute)
	if jobs = s.Scan(); len(jobs) != 0 {
		t.Fatalf("seguía después de EndedTTL: %+v", jobs)
	}
}
