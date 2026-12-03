package agent

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
)

// EventTypeQuestion carries a question a Claude session of the PC asked
// (AskUserQuestion) so it can be answered from the phone.
const EventTypeQuestion EventType = "question_request"

// QuestionCommandPrefix is the text a client sends back:
// "__ans__:<id>:<JSON object question -> answer>", or "__ans__:<id>:pc" to
// leave the question to the terminal.
const QuestionCommandPrefix = "__ans__:"

// Question mirrors one entry of AskUserQuestion's input.
type Question struct {
	Question    string           `json:"question"`
	Header      string           `json:"header,omitempty"`
	Options     []QuestionOption `json:"options,omitempty"`
	MultiSelect bool             `json:"multiSelect,omitempty"`
}

type QuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// QuestionStatus says how a question request ended.
type QuestionStatus string

const (
	QuestionAnswered  QuestionStatus = "answered"
	QuestionAtPC      QuestionStatus = "pc"
	QuestionTimeout   QuestionStatus = "timeout"
	QuestionNoClients QuestionStatus = "no_clients"
)

type questionReply struct {
	status  QuestionStatus
	answers map[string]string
}

var questions = struct {
	mu      sync.Mutex
	pending map[string]chan questionReply
	// events keeps each pending request, resent to a client that connects later.
	events map[string]Event
}{pending: make(map[string]chan questionReply), events: make(map[string]Event)}

// pendingQuestionEvents lists the requests still waiting, for ConnectSnapshot.
func pendingQuestionEvents() []Event {
	questions.mu.Lock()
	defer questions.mu.Unlock()
	out := make([]Event, 0, len(questions.events))
	for _, ev := range questions.events {
		out = append(out, ev)
	}
	return out
}

// AskQuestions broadcasts a question_request and blocks until a client answers,
// sends it back to the terminal, ctx expires, or nobody is connected.
func (s *Service) AskQuestions(ctx context.Context, qs []Question, workspace string) (map[string]string, QuestionStatus) {
	s.subMu.RLock()
	n := len(s.subscribers)
	s.subMu.RUnlock()
	if n == 0 || len(qs) == 0 {
		return nil, QuestionNoClients
	}
	id := newPermissionID()
	ch := make(chan questionReply, 1)
	ev := Event{Type: EventTypeQuestion, Title: workspace, Message: id, Questions: qs}
	questions.mu.Lock()
	questions.pending[id] = ch
	questions.events[id] = ev
	questions.mu.Unlock()
	defer func() {
		questions.mu.Lock()
		delete(questions.pending, id)
		delete(questions.events, id)
		questions.mu.Unlock()
	}()

	s.broadcast(ev, nil)
	select {
	case r := <-ch:
		return r.answers, r.status
	case <-ctx.Done():
		s.broadcast(Event{Type: EventTypeQuestion, Message: id, Done: true}, nil)
		return nil, QuestionTimeout
	}
}

// HandleQuestionCommand resolves a pending question from a "__ans__:" text.
// Returns false when text is not such a command.
func (s *Service) HandleQuestionCommand(text string) bool {
	if !strings.HasPrefix(text, QuestionCommandPrefix) {
		return false
	}
	id, payload, ok := strings.Cut(strings.TrimPrefix(text, QuestionCommandPrefix), ":")
	if !ok {
		return true
	}
	reply := questionReply{status: QuestionAtPC}
	if payload != "pc" {
		var answers map[string]string
		if json.Unmarshal([]byte(payload), &answers) != nil || len(answers) == 0 {
			return true
		}
		reply = questionReply{status: QuestionAnswered, answers: answers}
	}
	questions.mu.Lock()
	ch, found := questions.pending[id]
	if found {
		delete(questions.pending, id)
	}
	questions.mu.Unlock()
	if found {
		ch <- reply
		// Close the card on every other device.
		s.broadcast(Event{Type: EventTypeQuestion, Message: id, Done: true}, nil)
	}
	return true
}

// PendingQuestions lists the question requests still waiting for an answer.
func (s *Service) PendingQuestions() []Event { return pendingQuestionEvents() }

// QuestionsToggleReply builds the chat reply after flipping mobile_questions.
func QuestionsToggleReply(on bool) string {
	if on {
		return "Preguntas de Claude al cel: ACTIVADAS. Cuando una sesión de la PC te pregunte algo, te llega aquí (espera hasta 10 min; luego queda en la terminal)."
	}
	return "Preguntas de Claude al cel: DESACTIVADAS. Las preguntas se quedan solo en la terminal."
}
