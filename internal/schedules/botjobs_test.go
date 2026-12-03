package schedules

import (
	"path/filepath"
	"testing"
	"time"
)

func TestBotJobsEveryWithLimitAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.json")
	now := time.Date(2026, 12, 3, 15, 0, 0, 0, time.Local)
	s := OpenStore(path)
	s.now = func() time.Time { return now }

	j, err := s.Add(NewJobRequest{Text: "sube el siguiente módulo", Dir: "/tmp/agente-bot", EveryMs: (30 * time.Minute).Milliseconds(), Times: 3, Engine: "agy", SessionID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if j.NextAt != now.UnixMilli() || j.Human() != "Cada 30 min · quedan 3" {
		t.Fatalf("job %+v / %q", j, j.Human())
	}
	if up := j.Upcoming(5); len(up) != 3 {
		t.Fatalf("upcoming %v", up)
	}

	due := s.Due()
	if len(due) != 1 || !due[0].Running {
		t.Fatalf("due %+v", due)
	}
	if len(s.Due()) != 0 {
		t.Fatal("corrió dos veces la misma tanda")
	}
	s.Finish(j.ID, "Módulo 6 subido: abc123\n\nDetalles...")
	list := s.List()
	if len(list) != 1 || list[0].Fires[0].Result != "Módulo 6 subido: abc123" || list[0].Source != SourceBot || !list[0].Cancelable {
		t.Fatalf("list %+v", list)
	}
	if got := time.UnixMilli(list[0].Upcoming[0]); !got.Equal(now.Add(30 * time.Minute)) {
		t.Fatalf("siguiente %v", got)
	}

	// Second run starts, then the service restarts mid-run.
	now = now.Add(30 * time.Minute)
	if len(s.Due()) != 1 {
		t.Fatal("no tocó la segunda")
	}
	now = now.Add(5 * time.Minute)
	s2 := OpenStore(path)
	s2.now = func() time.Time { return now }
	list = s2.List()
	if len(list) != 1 || list[0].EndedAt != 0 || list[0].Fires[1].Result == "" {
		t.Fatalf("tras reinicio %+v", list)
	}
	if got := time.UnixMilli(list[0].Upcoming[0]); !got.Equal(now.Add(25 * time.Minute)) {
		t.Fatalf("siguiente tras reinicio %v", got)
	}

	// Third and last run.
	now = now.Add(25 * time.Minute)
	if len(s2.Due()) != 1 {
		t.Fatal("no tocó la tercera")
	}
	s2.Finish(j.ID, "Módulo 8 subido")
	list = s2.List()
	if list[0].EndedAt == 0 || len(list[0].Upcoming) != 0 {
		t.Fatalf("debió terminar %+v", list[0])
	}
	now = now.Add(EndedTTL + time.Minute)
	if len(s2.List()) != 0 {
		t.Fatal("seguía después de EndedTTL")
	}
}

func TestBotJobsOneShotCancelAndValidation(t *testing.T) {
	s := OpenStore("")
	now := time.Date(2026, 12, 3, 15, 0, 0, 0, time.Local)
	s.now = func() time.Time { return now }
	j, err := s.Add(NewJobRequest{Kind: KindCommand, Text: "git push", Dir: "/tmp", AtMs: now.Add(time.Hour).UnixMilli()})
	if err != nil || j.Recurring() || j.Human() != "Una vez · comando" {
		t.Fatalf("%+v %v", j, err)
	}
	if !s.Cancel(j.ID) || s.Cancel(j.ID) {
		t.Fatal("cancelar")
	}
	now = now.Add(2 * time.Hour)
	if len(s.Due()) != 0 {
		t.Fatal("corrió una cancelada")
	}
	for _, bad := range []NewJobRequest{
		{Text: "", EveryMs: 60000},
		{Text: "x", EveryMs: 1000},
		{Text: "x"},
		{Text: "x", Cron: "nope"},
		{Kind: KindCommand, Text: "ls", EveryMs: 60000},
	} {
		if _, err := s.Add(bad); err == nil {
			t.Fatalf("aceptó %+v", bad)
		}
	}
}
