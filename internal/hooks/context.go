package hooks

import (
	"encoding/json"
	"fmt"
)

// ScheduleRule tells the agents to schedule work through the bot. Claude gets it
// from the SessionStart hook; AGY reads the same text from ~/.gemini/GEMINI.md.
const ScheduleRule = `## Tareas programadas (agente-bot)

Para cualquier cosa que deba correr más tarde o repetirse (subir commits cada cierto tiempo, un push a cierta hora, recordatorios), usa ` + "`agente-bot programar`" + `. No uses para eso un script en segundo plano con ` + "`sleep`" + `, ni ` + "`nohup`" + `, ` + "`at`" + `, crontab o ` + "`CronCreate`" + `: esos procesos mueren cuando se reinicia el servicio o se cierra la sesión, y en el celular no se ven bien. Las tareas de ` + "`agente-bot programar`" + ` se guardan en disco, sobreviven reinicios y salen en la línea de tiempo del celular, con botón para cancelar.

- Trabajo fijo (git push de commits ya preparados, correr un script): usa ` + "`--comando`" + `. Para una secuencia, escribe un script que haga UN paso por corrida (el siguiente pendiente, sin repetir los hechos) y prográmalo con ` + "`agente-bot programar --cada 30m --veces N --comando \"./script.sh\" --dir <carpeta>`" + `.
- Trabajo que necesita al agente: sin ` + "`--comando`" + `. El texto se manda al agente del chat de la app, así que debe entenderse solo, sin el contexto de esta sesión.
- Ver las tareas: ` + "`agente-bot programar --lista`" + `. Cancelar: ` + "`agente-bot programar --cancelar ID`" + `. Todas las opciones: ` + "`agente-bot programar --help`" + `.
- Excepción en Claude: usa ` + "`CronCreate`" + ` solo si la tarea necesita el contexto de esta misma sesión y la sesión va a seguir abierta.
`

// RunSessionContextHook is a Claude Code SessionStart hook: it adds ScheduleRule
// to the session's context.
func RunSessionContextHook() {
	b, err := json.Marshal(map[string]any{
		"hookSpecificOutput": map[string]string{
			"hookEventName":     "SessionStart",
			"additionalContext": ScheduleRule,
		},
	})
	if err == nil {
		fmt.Println(string(b))
	}
}
