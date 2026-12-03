package relay

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

func TestServeHTTPRPC(t *testing.T) {
	SetLocalHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		f, h, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		data, _ := io.ReadAll(f)
		_ = json.NewEncoder(w).Encode(map[string]string{"name": h.Filename, "data": string(data), "target": r.FormValue("target")})
	}), "tok")
	defer SetLocalHTTP(nil, "")

	call := func(req httpRPCRequest) httpRPCResult {
		req.Type = "http"
		b, _ := json.Marshal(req)
		if !isHTTPRPC(b) {
			t.Fatal("no se reconoció como http")
		}
		return serveHTTPRPC(b)
	}

	res := call(httpRPCRequest{ID: "1", Method: "POST", Path: "/avatar/from-photo", Fields: map[string]string{"target": "cwd"},
		FileName: "cara.jpg", FileB64: base64.StdEncoding.EncodeToString([]byte("jpeg"))})
	body, _ := base64.StdEncoding.DecodeString(res.BodyB64)
	if res.ID != "1" || res.Status != 200 || string(body) != `{"data":"jpeg","name":"cara.jpg","target":"cwd"}`+"\n" {
		t.Fatalf("respuesta: %+v %s", res, body)
	}
	if res := call(httpRPCRequest{ID: "2", Path: "/permission"}); res.Status != http.StatusForbidden {
		t.Fatalf("/permission debe estar bloqueado, got %d", res.Status)
	}
	if res := call(httpRPCRequest{ID: "3", Path: "/apk"}); res.Status != http.StatusForbidden {
		t.Fatalf("/apk debe estar bloqueado, got %d", res.Status)
	}
}
