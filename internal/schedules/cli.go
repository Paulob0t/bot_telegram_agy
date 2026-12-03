package schedules

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const cliUsage = `Programa una tarea en el agente-bot. Sobrevive a reinicios del servicio y
sale en la línea de tiempo del celular (Actividad › Programadas).

  agente-bot programar [opciones] "texto"
  agente-bot programar --lista
  agente-bot programar --cancelar ID

Cuándo (una de estas; --cada y --cron se combinan con --en/--a para el inicio):
  --en 30m            una vez, dentro de 30 min (también 2h, 1h30m, 1d)
  --a 15:30           una vez, a esa hora (hoy, o mañana si ya pasó)
  --cada 30m          repetir cada 30 min; arranca ya salvo --en/--a
  --cron "7 * * * *"  repetir con cron de 5 campos, hora local
  --veces N           parar después de N corridas

Qué:
  "texto"             por defecto, un prompt para el agente del mismo chat de la app
  --comando           el texto es un comando de bash (ej. "git push")
  --dir DIR           carpeta del comando (por defecto, la actual)

Ejemplo: subir un módulo cada 30 min, 3 veces, empezando ya:
  agente-bot programar --cada 30m --veces 3 "Sube el siguiente módulo pendiente del plan"
`

// RunCLI is the "agente-bot programar" subcommand; it talks to the running
// service at baseURL. Returns the process exit code.
func RunCLI(baseURL, token string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("programar", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, cliUsage) }
	in := fs.String("en", "", "")
	at := fs.String("a", "", "")
	every := fs.String("cada", "", "")
	cron := fs.String("cron", "", "")
	times := fs.Int("veces", 0, "")
	command := fs.Bool("comando", false, "")
	dir := fs.String("dir", "", "")
	list := fs.Bool("lista", false, "")
	cancel := fs.String("cancelar", "", "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	c := cliClient{base: strings.TrimRight(baseURL, "/"), token: token}

	switch {
	case *list:
		var jobs []Job
		if err := c.do(http.MethodGet, "/schedule", nil, &jobs); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if len(jobs) == 0 {
			fmt.Fprintln(stdout, "Sin tareas programadas.")
		}
		for _, j := range jobs {
			state := "activa"
			if j.EndedAt > 0 {
				state = "terminada"
			}
			next := ""
			if len(j.Upcoming) > 0 {
				next = " · próxima " + time.UnixMilli(j.Upcoming[0]).Format("02 Jan 15:04")
			}
			fmt.Fprintf(stdout, "%s  [%s, %s] %s · %s%s\n    %s\n", j.ID, j.Source, state, j.Project, j.Human, next, firstLine(j.Prompt))
		}
		return 0
	case *cancel != "":
		if err := c.do(http.MethodPost, "/schedule/cancel", map[string]string{"id": *cancel}, nil); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintf(stdout, "Cancelada %s.\n", *cancel)
		return 0
	}

	text := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if text == "" {
		fs.Usage()
		return 2
	}
	now := time.Now()
	req := NewJobRequest{
		Kind:      KindPrompt,
		Engine:    callerEngine(),
		SessionID: os.Getenv("AGENTE_BOT_SESSION"),
		Text:      text,
		Cron:      *cron,
		Times:     *times,
	}
	if *command {
		req.Kind = KindCommand
	}
	req.Dir = *dir
	if req.Dir == "" {
		req.Dir, _ = os.Getwd()
	}
	if *every != "" {
		d, err := parseDuration(*every)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		req.EveryMs = d.Milliseconds()
	}
	switch {
	case *in != "":
		d, err := parseDuration(*in)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		req.AtMs = now.Add(d).UnixMilli()
	case *at != "":
		t, err := parseClock(*at, now)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		req.AtMs = t.UnixMilli()
	}
	var job BotJob
	if err := c.do(http.MethodPost, "/schedule", req, &job); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "Programada %s: %s. Primera corrida: %s. Cancela con: agente-bot programar --cancelar %s\n",
		job.ID, job.Human(), time.UnixMilli(job.NextAt).Format("02 Jan 15:04"), job.ID)
	return 0
}

// parseDuration accepts Go durations plus "min" and whole days ("1d").
func parseDuration(s string) (time.Duration, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "min", "m")
	if strings.HasSuffix(s, "d") {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("duración inválida %q", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("duración inválida %q (usa 30m, 2h, 1h30m, 1d)", s)
	}
	return d, nil
}

// parseClock reads "15:30" as the next time the clock shows it.
func parseClock(s string, now time.Time) (time.Time, error) {
	t, err := time.ParseInLocation("15:04", strings.TrimSpace(s), now.Location())
	if err != nil {
		return time.Time{}, fmt.Errorf("hora inválida %q (usa 15:30)", s)
	}
	at := time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), 0, 0, now.Location())
	if !at.After(now) {
		at = at.AddDate(0, 0, 1)
	}
	return at, nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

type cliClient struct {
	base, token string
}

func (c cliClient) do(method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("el servicio agente-bot no responde (%v); ¿está corriendo agent.service?", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s", strings.TrimSpace(string(raw)))
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// callerEngine says which agent ran this command: the app sets
// AGENTE_BOT_ENGINE; from a terminal session it is the nearest claude or agy
// among the parent processes.
func callerEngine() string {
	if e := strings.TrimSpace(os.Getenv("AGENTE_BOT_ENGINE")); e != "" {
		return e
	}
	pid := os.Getppid()
	for depth := 0; depth < 32 && pid > 1; depth++ {
		if comm, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/comm"); err == nil {
			switch strings.TrimSpace(string(comm)) {
			case "claude":
				return "claude"
			case "agy":
				return "agy"
			}
		}
		raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			break
		}
		st := string(raw)
		f := strings.Fields(st[strings.LastIndexByte(st, ')')+1:])
		if len(f) < 2 {
			break
		}
		pid, _ = strconv.Atoi(f[1])
	}
	return ""
}
