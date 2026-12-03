// Package e2e encrypts the messages between the phone and the PC worker, so the
// hub and the Cloudflare tunnel in between only forward bytes they cannot read.
//
// Wire format: {"type":"e2e","n":<base64 nonce>,"c":<base64 AES-256-GCM ciphertext>}.
// The plaintext is {"ts":<unix seconds>,"m":<the original JSON message>}. Each
// direction uses its own additional data, so a message cannot be bounced back
// to its sender, and the receiver rejects stale or repeated messages.
package e2e

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Directions, used as AES-GCM additional data.
const (
	ToWorker = "hypragent-e2e-v1:client->worker"
	ToClient = "hypragent-e2e-v1:worker->client"
)

// MaxSkew bounds how old (or how far ahead, for clock drift) a message may be.
const MaxSkew = 5 * time.Minute

var ErrNotEnvelope = errors.New("e2e: mensaje sin cifrar")

type envelope struct {
	Type  string `json:"type"`
	Nonce string `json:"n"`
	Data  string `json:"c"`
}

type inner struct {
	TS  int64           `json:"ts"`
	Msg json.RawMessage `json:"m"`
}

// Box seals outgoing and opens incoming messages with one shared key.
type Box struct {
	aead cipher.AEAD
	now  func() time.Time

	mu   sync.Mutex
	seen map[string]time.Time
}

// ParseKey decodes the base64 E2E_KEY (32 bytes, AES-256).
func ParseKey(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	key, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		key, err = base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
	}
	if err != nil {
		return nil, fmt.Errorf("e2e: E2E_KEY no es base64: %w", err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("e2e: E2E_KEY debe medir 32 bytes, mide %d", len(key))
	}
	return key, nil
}

func New(key []byte) (*Box, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead, now: time.Now, seen: make(map[string]time.Time)}, nil
}

// Seal encrypts one JSON message for the given direction.
func (b *Box) Seal(msg []byte, direction string) ([]byte, error) {
	plain, err := json.Marshal(inner{TS: b.now().Unix(), Msg: msg})
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	sealed := b.aead.Seal(nil, nonce, plain, []byte(direction))
	return json.Marshal(envelope{
		Type:  "e2e",
		Nonce: base64.StdEncoding.EncodeToString(nonce),
		Data:  base64.StdEncoding.EncodeToString(sealed),
	})
}

// Open decrypts one envelope sent in the given direction and returns the original
// JSON message. Plaintext, tampered, stale and repeated messages are rejected.
func (b *Box) Open(raw []byte, direction string) ([]byte, error) {
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Type != "e2e" {
		return nil, ErrNotEnvelope
	}
	nonce, err := base64.StdEncoding.DecodeString(env.Nonce)
	if err != nil || len(nonce) != b.aead.NonceSize() {
		return nil, errors.New("e2e: nonce inválido")
	}
	data, err := base64.StdEncoding.DecodeString(env.Data)
	if err != nil {
		return nil, errors.New("e2e: datos inválidos")
	}
	plain, err := b.aead.Open(nil, nonce, data, []byte(direction))
	if err != nil {
		return nil, errors.New("e2e: no se pudo descifrar (llave distinta o mensaje alterado)")
	}
	var in inner
	if err := json.Unmarshal(plain, &in); err != nil {
		return nil, errors.New("e2e: contenido inválido")
	}
	now := b.now()
	sent := time.Unix(in.TS, 0)
	if now.Sub(sent) > MaxSkew || sent.Sub(now) > MaxSkew {
		return nil, errors.New("e2e: mensaje fuera de tiempo")
	}
	if !b.firstSeen(env.Nonce, now) {
		return nil, errors.New("e2e: mensaje repetido")
	}
	return in.Msg, nil
}

// firstSeen remembers nonces for the skew window, long enough to catch any replay
// the timestamp check still lets through.
func (b *Box) firstSeen(nonce string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, dup := b.seen[nonce]; dup {
		return false
	}
	for n, t := range b.seen {
		if now.Sub(t) > 2*MaxSkew {
			delete(b.seen, n)
		}
	}
	b.seen[nonce] = now
	return true
}
