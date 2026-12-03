package agent

import (
	"context"
	"testing"
	"time"
)

func TestAskQuestionsAnsweredFromPhone(t *testing.T) {
	s := &Service{subscribers: map[int]func(Event){}}
	got := make(chan Event, 4)
	s.Subscribe(func(ev Event) { got <- ev })
	qs := []Question{{Question: "¿Color?", Options: []QuestionOption{{Label: "Rojo"}, {Label: "Verde"}}}}

	done := make(chan struct{})
	var answers map[string]string
	var status QuestionStatus
	go func() {
		answers, status = s.AskQuestions(context.Background(), qs, "demo")
		close(done)
	}()
	ev := <-got
	if ev.Type != EventTypeQuestion || len(ev.Questions) != 1 || ev.Message == "" {
		t.Fatalf("evento %+v", ev)
	}
	if len(s.PendingQuestions()) != 1 {
		t.Fatal("la pregunta pendiente no queda para un cliente que se conecte después")
	}
	if !s.HandleQuestionCommand(QuestionCommandPrefix + ev.Message + `:{"¿Color?":"Verde"}`) {
		t.Fatal("no reconoció el comando")
	}
	<-done
	if status != QuestionAnswered || answers["¿Color?"] != "Verde" {
		t.Fatalf("%s %v", status, answers)
	}
	if len(s.PendingQuestions()) != 0 {
		t.Fatal("quedó pendiente tras contestar")
	}
}

func TestAskQuestionsLeftToPC(t *testing.T) {
	s := &Service{subscribers: map[int]func(Event){}}
	got := make(chan Event, 4)
	s.Subscribe(func(ev Event) { got <- ev })
	res := make(chan QuestionStatus, 1)
	go func() {
		_, st := s.AskQuestions(context.Background(), []Question{{Question: "x"}}, "")
		res <- st
	}()
	ev := <-got
	s.HandleQuestionCommand(QuestionCommandPrefix + ev.Message + ":pc")
	if st := <-res; st != QuestionAtPC {
		t.Fatalf("status %s", st)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, st := s.AskQuestions(ctx, []Question{{Question: "x"}}, ""); st != QuestionTimeout {
		t.Fatalf("timeout: %s", st)
	}
	empty := &Service{subscribers: map[int]func(Event){}}
	if _, st := empty.AskQuestions(context.Background(), []Question{{Question: "x"}}, ""); st != QuestionNoClients {
		t.Fatalf("sin clientes: %s", st)
	}
}
