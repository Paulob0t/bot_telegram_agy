package hooks

import (
	"encoding/json"
	"testing"
)

func TestQuestionHookOutputFillsAnswers(t *testing.T) {
	in := map[string]any{"questions": []any{map[string]any{"question": "¿Color?"}}}
	out, ok := questionHookOutput(in, map[string]string{"¿Color?": "Verde"})
	if !ok {
		t.Fatal("sin salida")
	}
	var parsed struct {
		H struct {
			Event    string         `json:"hookEventName"`
			Decision string         `json:"permissionDecision"`
			Input    map[string]any `json:"updatedInput"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatal(err)
	}
	ans, _ := parsed.H.Input["answers"].(map[string]any)
	if parsed.H.Event != "PreToolUse" || parsed.H.Decision != "allow" || ans["¿Color?"] != "Verde" || parsed.H.Input["questions"] == nil {
		t.Fatalf("%s", out)
	}
	if _, has := in["answers"]; has {
		t.Fatal("modificó la entrada original")
	}
}
