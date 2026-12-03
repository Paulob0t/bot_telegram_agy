package relay

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"
)

var tryCloudflareRegex = regexp.MustCompile(`https://[a-zA-Z0-9-]+\.trycloudflare\.com`)

// findExecutable avoids os/exec.LookPath (which uses faccessat2, blocked by Android seccomp).
func findExecutable(name string) string {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		p := filepath.Join(dir, name)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return name
}

// RunCloudflaredLoop starts cloudflared with HTTP/2, captures the trycloudflare URL from stderr,
// publishes it to the GitHub Gist, and restarts the tunnel if it exits.
func RunCloudflaredLoop(ctx context.Context, port int, gistToken, gistID string) {
	target := fmt.Sprintf("http://localhost:%d", port)
	bin := findExecutable("cloudflared")
	for {
		if ctx.Err() != nil {
			return
		}

		cmd := exec.CommandContext(ctx, bin, "tunnel", "--protocol", "http2", "--url", target)
		stderr, err := cmd.StderrPipe()
		if err != nil {
			log.Printf("relay hub: error creando pipe stderr de cloudflared: %v", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
				continue
			}
		}

		if err := cmd.Start(); err != nil {
			log.Printf("relay hub: error iniciando cloudflared: %v", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
				continue
			}
		}

		published := false
		runCtx, stopWatch := context.WithCancel(ctx)
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			line := scanner.Text()
			if !published {
				// api.trycloudflare.com is the endpoint cloudflared asks, not the tunnel.
				if match := tryCloudflareRegex.FindString(line); match != "" && match != "https://api.trycloudflare.com" {
					published = true
					log.Printf("relay hub: túnel activo en %s", match)
					go watchTunnel(runCtx, cmd, match, gistToken, gistID)
				}
			}
		}

		err = cmd.Wait()
		stopWatch()
		if ctx.Err() != nil {
			return
		}
		log.Printf("relay hub: cloudflared terminó (%v), reiniciando en 3s...", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

const (
	tunnelCheckEvery = 45 * time.Second
	tunnelMaxFails   = 3
	tunnelReadyTries = 20
	tunnelDNSDelay   = 20 * time.Second
)

// watchTunnel publishes url to the Gist, retrying until it succeeds, and kills
// cloudflared when the tunnel stops answering: a quick tunnel can die while the
// process lives on, leaving the phone with a hostname that no longer resolves.
func watchTunnel(ctx context.Context, cmd *exec.Cmd, url, gistToken, gistID string) {
	published := false
	fails := 0
	client := tunnelCheckClient()
	// Publishing before the hostname resolves sends the phone to an NXDOMAIN that
	// its resolver then caches for minutes: wait until the tunnel answers first.
	// Even asking early poisons the caches (1.1.1.1 keeps the NXDOMAIN ~45s), and
	// the record shows up about 15s after cloudflared prints the URL: hold off.
	select {
	case <-ctx.Done():
		return
	case <-time.After(tunnelDNSDelay):
	}
	for i := 0; i < tunnelReadyTries && !tunnelAlive(ctx, client, url); i++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
	for {
		if !published {
			if err := UpdateGistHubURL(ctx, gistToken, gistID, url); err != nil {
				log.Printf("relay hub: error actualizando Gist (reintento en 10s): %v", err)
			} else {
				published = true
				log.Printf("relay hub: Gist actualizado con %s", url)
			}
		}
		wait := tunnelCheckEvery
		if !published {
			wait = 10 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if tunnelAlive(ctx, client, url) {
			fails = 0
			continue
		}
		fails++
		log.Printf("relay hub: túnel sin respuesta (%d/%d)", fails, tunnelMaxFails)
		if fails >= tunnelMaxFails {
			log.Printf("relay hub: túnel muerto, reiniciando cloudflared")
			_ = cmd.Process.Kill()
			return
		}
	}
}

// tunnelAlive reports whether the hub answers through the tunnel. Any reply from
// the hub counts (/ws/client without credentials answers 401); a network error or
// Cloudflare's 530 means the tunnel itself is gone.
func tunnelAlive(ctx context.Context, client *http.Client, url string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/ws/client", nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode != 530
}

// tunnelCheckClient resolves through 1.1.1.1 instead of the system resolver: the
// router caches the NXDOMAIN of a hostname asked for before it existed, which
// would keep a fresh tunnel looking dead for minutes.
func tunnelCheckClient() *http.Client {
	resolver := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, "1.1.1.1:53")
		},
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, Resolver: resolver}
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: &http.Transport{DialContext: dialer.DialContext, ForceAttemptHTTP2: true},
	}
}
