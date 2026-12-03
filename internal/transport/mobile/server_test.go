package mobile

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"agente-bot/internal/agent"
	"agente-bot/internal/config"
	"agente-bot/internal/executor"
	"agente-bot/internal/state"
)

func TestMobileWSAuthAndLifecycle(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{
		HomeDir:        tmp,
		StateCachePath: tmp + "/state.json",
		UsageCachePath: tmp + "/usage.json",
		MobileWSToken:  "secreto-tailscale-123",
	}
	st := state.New(cfg)
	ag := agent.New(cfg, st)

	ag.SetRunner(func(ctx context.Context, cfg *config.Config, st *state.BotSessionState, prompt string, cb executor.StreamCallbacks) (string, error) {
		cb.OnState("thinking")
		cb.OnState("speaking")
		cb.OnChunk("Respuesta parcial", "", false)
		cb.OnChunk("Respuesta final móvil", "", true)
		return "Respuesta final móvil", nil
	})

	srv := NewServer(cfg, ag)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Verificar rechazo 401 sin token
	resp, err := http.Get(ts.URL + "/ws")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("esperaba 401 sin token, recibió %d", resp.StatusCode)
	}

	// 2. Conectar por WebSocket con Authorization: Bearer
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	hdr := http.Header{"Authorization": {"Bearer secreto-tailscale-123"}}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("handshake falló: %v", err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))

	// 3. Leer mensaje inicial de estado idle
	var initEv agent.Event
	if err := conn.ReadJSON(&initEv); err != nil || initEv.Type != agent.EventTypeState || initEv.State != agent.StateIdle {
		t.Fatalf("evento inicial inesperado: %+v (%v)", initEv, err)
	}

	// 4. Ping desde el cliente: el servidor responde Pong con el mismo payload
	pong := make(chan string, 1)
	conn.SetPongHandler(func(data string) error { pong <- data; return nil })
	if err := conn.WriteControl(websocket.PingMessage, []byte("hb"), time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	// 5. Enviar mensaje JSON desde cliente Flutter -> Servidor Go
	clientMsg, _ := json.Marshal(map[string]any{
		"user_id":   "paulo_flutter",
		"text":      "hola agente",
		"timestamp": time.Now().Unix(),
	})
	if err := conn.WriteMessage(websocket.TextMessage, clientMsg); err != nil {
		t.Fatal(err)
	}

	// 6. Recibir secuencia de estados y chunks hasta regresar a idle
	var sawThinking, sawSpeaking, sawDoneChunk, sawFinalIdle bool
	for !(sawThinking && sawSpeaking && sawDoneChunk && sawFinalIdle) {
		var ev agent.Event
		if err := conn.ReadJSON(&ev); err != nil {
			t.Fatalf("error leyendo stream WS: %v", err)
		}
		switch ev.Type {
		case agent.EventTypeState:
			switch ev.State {
			case agent.StateThinking:
				sawThinking = true
			case agent.StateSpeaking:
				sawSpeaking = true
			case agent.StateIdle:
				if sawDoneChunk {
					sawFinalIdle = true
				}
			}
		case agent.EventTypeChunk:
			if ev.Done && strings.HasPrefix(ev.Text, "Respuesta final móvil") {
				sawDoneChunk = true
			}
		}
	}
	select {
	case got := <-pong:
		if got != "hb" {
			t.Fatalf("Pong con payload %q, esperaba hb", got)
		}
	default:
		t.Fatal("el servidor no respondió el Ping")
	}
}
