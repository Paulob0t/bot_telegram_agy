package e2e

import (
	"bytes"
	"encoding/base64"
	"testing"
	"time"
)

func newBox(t *testing.T) *Box {
	t.Helper()
	key, err := ParseKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(key)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRoundTrip(t *testing.T) {
	b := newBox(t)
	msg := []byte(`{"text":"hola"}`)
	sealed, err := b.Seal(msg, ToWorker)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("hola")) {
		t.Fatal("el sobre deja ver el texto")
	}
	got, err := b.Open(sealed, ToWorker)
	if err != nil || string(got) != string(msg) {
		t.Fatalf("got %s, %v", got, err)
	}
}

func TestRejects(t *testing.T) {
	b := newBox(t)
	sealed, _ := b.Seal([]byte(`{}`), ToWorker)

	if _, err := b.Open(sealed, ToClient); err == nil {
		t.Fatal("aceptó un mensaje de la dirección contraria")
	}
	if _, err := b.Open([]byte(`{"text":"hola"}`), ToWorker); err != ErrNotEnvelope {
		t.Fatalf("texto plano: %v", err)
	}
	if _, err := b.Open(sealed, ToWorker); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Open(sealed, ToWorker); err == nil {
		t.Fatal("aceptó un mensaje repetido")
	}

	b.now = func() time.Time { return time.Now().Add(-10 * time.Minute) }
	old, _ := b.Seal([]byte(`{}`), ToWorker)
	b.now = time.Now
	if _, err := b.Open(old, ToWorker); err == nil {
		t.Fatal("aceptó un mensaje viejo")
	}

	other, _ := New(bytes.Repeat([]byte{9}, 32))
	foreign, _ := other.Seal([]byte(`{}`), ToWorker)
	if _, err := b.Open(foreign, ToWorker); err == nil {
		t.Fatal("aceptó otra llave")
	}
}

func TestParseKeyLength(t *testing.T) {
	if _, err := ParseKey(base64.StdEncoding.EncodeToString([]byte("corta"))); err == nil {
		t.Fatal("aceptó una llave corta")
	}
}
