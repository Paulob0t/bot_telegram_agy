package commands

import (
	"testing"

	"agente-bot/internal/config"
	"agente-bot/internal/models"
	"agente-bot/internal/state"
)

func TestAgyWorkspaceIsExactFolder(t *testing.T) {
	uris := `["file:///home/paulobot"]`
	if !agyWorkspaceIs(uris, "/home/paulobot") {
		t.Fatal("misma carpeta debe coincidir")
	}
	if !agyWorkspaceIs(`["file:///home/paulobot/"]`, "/home/paulobot/") {
		t.Fatal("barra final debe coincidir")
	}
	if agyWorkspaceIs(`["file:///home/paulobot/Projects/x"]`, "/home/paulobot") {
		t.Fatal("subcarpeta no debe coincidir con la carpeta padre")
	}
}

func TestSetModelKeepsEachEnginesChoice(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{HomeDir: tmp, StateCachePath: tmp + "/state.json", BaseCLIDir: tmp}
	st := state.New(cfg)
	var replies []any
	e := Env{Cfg: cfg, Global: st, Session: st, Send: func(v any) error { replies = append(replies, v); return nil }}

	st.CurrentEngine = "claude"
	e.setModel("opus")
	st.CurrentEngine = "agy"
	e.setModel("gemini-4-neon-high")

	if st.ClaudeModel != "opus" || st.CurrentModel != "gemini-4-neon-high" {
		t.Fatalf("claude=%q agy=%q", st.ClaudeModel, st.CurrentModel)
	}
	st.CurrentEngine = "claude"
	if got := models.CatalogFor(cfg, st); got[0].ID != "opus" {
		t.Fatalf("con Claude el selector debe ofrecer modelos de Claude, got %v", got[0])
	}
}
