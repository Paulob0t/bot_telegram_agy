package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"agente-bot/internal/agent"
	"agente-bot/internal/config"
	"agente-bot/internal/hooks"
	"agente-bot/internal/relay"
	"agente-bot/internal/schedules"
	"agente-bot/internal/state"
	"agente-bot/internal/tokens"
	"agente-bot/internal/transport/mobile"
)

func main() {
	modeFlag := flag.String("mode", "", "Modo de operación relay: hub o worker")
	portFlag := flag.Int("port", 0, "Puerto HTTP/WebSocket para modo hub (default 8080 o PORT)")
	roleFlag := flag.String("role", "pc", "Rol del worker: pc (primario) o cel (respaldo)")
	hubURLFlag := flag.String("hub-url", "", "URL directa del Hub para worker (ej. ws://127.0.0.1:8080/ws/worker?role=cel)")
	flag.Parse()

	mode := strings.ToLower(strings.TrimSpace(*modeFlag))
	if mode == "hub" {
		hubSecret := strings.TrimSpace(os.Getenv("HUB_SECRET"))
		gistToken := strings.TrimSpace(os.Getenv("GITHUB_GIST_TOKEN"))
		gistID := strings.TrimSpace(os.Getenv("GITHUB_GIST_ID"))
		if hubSecret == "" || gistToken == "" || gistID == "" {
			log.Fatalf("✕ HUB_SECRET, GITHUB_GIST_TOKEN y GITHUB_GIST_ID son requeridos en modo hub")
		}
		port := *portFlag
		if port <= 0 {
			if p, err := strconv.Atoi(strings.TrimSpace(os.Getenv("PORT"))); err == nil && p > 0 {
				port = p
			} else {
				port = 8080
			}
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := relay.NewHubServer(hubSecret).Run(ctx, port, gistToken, gistID); err != nil {
			log.Fatalf("✕ relay hub: %v", err)
		}
		return
	}

	cwd, _ := os.Getwd()
	cfg, err := config.Load(cwd)
	if err != nil {
		log.Fatalf("✕ %v", err)
	}

	st := state.New(cfg)

	// Subcomandos CLI: dialog, stats, hook agy|claude|claude-perm|claude-ask|session-context, notify, mobile-info
	if args := flag.Args(); len(args) > 0 {
		switch args[0] {
		case "dialog", "token-dialog":
			tokens.ShowRofiDialog(cfg, true)
			return
		case "stats", "ai-token-stats":
			useCache := len(args) > 1 && args[1] == "--cached"
			var q tokens.Quotas
			if useCache {
				q = tokens.LoadCachedOrFetch(cfg, time.Minute)
			} else {
				q = tokens.FetchAll(cfg)
				_ = tokens.WriteWaybarJSON(cfg)
			}
			raw, _ := json.Marshal(q)
			fmt.Println(string(raw))
			return
		case "hook":
			if len(args) > 1 && args[1] == "session-context" {
				hooks.RunSessionContextHook()
			} else if len(args) > 1 && args[1] == "claude-ask" {
				hooks.RunClaudeQuestionHook(cfg, st)
			} else if len(args) > 1 && args[1] == "claude-perm" {
				hooks.RunClaudePermissionHook(cfg, st)
			} else if len(args) > 1 && args[1] == "claude" {
				hooks.RunClaudeHook(cfg, st)
			} else {
				hooks.RunAgyHook(cfg, st)
			}
			return
		case "notify":
			os.Exit(hooks.RunNotifyCLI(cfg, st, args[1:]))
		case "programar", "schedule":
			os.Exit(schedules.RunCLI(cfg.LocalMobileURL(), cfg.MobileWSToken, args[1:], os.Stdout, os.Stderr))
		case "mobile-info":
			fmt.Println(mobile.FormatConnectionInfo(cfg))
			return
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if mode == "worker" {
		hubSecret := strings.TrimSpace(os.Getenv("HUB_SECRET"))
		if hubSecret == "" {
			log.Fatalf("✕ HUB_SECRET es requerido en modo worker")
		}
		ag := agent.New(cfg, st)
		startScheduler(ctx, cfg, st, ag)
		go ag.RunProcessMonitor(ctx)
		if directURL := strings.TrimSpace(*hubURLFlag); directURL != "" {
			if !strings.Contains(directURL, "role=") {
				sep := "?"
				if strings.Contains(directURL, "?") {
					sep = "&"
				}
				directURL += sep + "role=" + strings.TrimSpace(*roleFlag)
			}
			relay.RunWorkerWithURL(ctx, cfg, st, ag, directURL, hubSecret)
			return
		}
		gistToken := strings.TrimSpace(os.Getenv("GITHUB_GIST_TOKEN"))
		gistID := strings.TrimSpace(os.Getenv("GITHUB_GIST_ID"))
		if gistToken == "" || gistID == "" {
			log.Fatalf("✕ GITHUB_GIST_TOKEN y GITHUB_GIST_ID son requeridos en modo worker")
		}
		relay.RunWorker(ctx, cfg, st, ag, hubSecret, gistToken, gistID)
		return
	}

	ag := agent.New(cfg, st)
	startScheduler(ctx, cfg, st, ag)
	go ag.RunProcessMonitor(ctx)
	mobileSrv := mobile.NewServer(cfg, ag, st)
	// The hub worker answers the phone's HTTP calls with this same server.
	relay.SetLocalHTTP(mobileSrv.Handler(), cfg.MobileWSToken)
	if hubSecret := strings.TrimSpace(os.Getenv("HUB_SECRET")); hubSecret != "" {
		// HUB_URL points at a hub on this same machine, skipping the round trip
		// through the Cloudflare tunnel that Gist discovery would take.
		if hubURL := strings.TrimSpace(os.Getenv("HUB_URL")); hubURL != "" {
			go relay.RunWorkerWithURL(ctx, cfg, st, ag, hubURL, hubSecret)
			mobileSrv.Run(ctx)
			return
		}
		gistToken := strings.TrimSpace(os.Getenv("GITHUB_GIST_TOKEN"))
		gistID := strings.TrimSpace(os.Getenv("GITHUB_GIST_ID"))
		if gistToken != "" && gistID != "" {
			go relay.RunWorker(ctx, cfg, st, ag, hubSecret, gistToken, gistID)
		}
	}
	mobileSrv.Run(ctx)
}

// startScheduler runs the tasks scheduled with "agente-bot programar"; they are
// kept on disk, so they survive restarts of this service.
func startScheduler(ctx context.Context, cfg *config.Config, st *state.BotSessionState, ag *agent.Service) {
	ag.EnableScheduler(filepath.Join(cfg.BaseCLIDir, "scheduled_jobs.json"), func(sid string) *state.BotSessionState {
		return relay.ChatState(st, sid)
	})
	go ag.RunScheduler(ctx)
}
