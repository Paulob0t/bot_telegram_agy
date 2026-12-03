package relay

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
)

// The phone's HTTP calls (avatar from photo, uploads, Obsidian) travel through the
// hub as WebSocket messages, sealed like the rest, and run here against the PC's
// own mobile server: the hub exposes no HTTP endpoint of the PC.

// httpRPCPaths are the only endpoints reachable this way. Hooks (/notify,
// /permission) and the APK download stay local.
var httpRPCPaths = map[string]bool{
	"/upload":            true,
	"/avatar/from-photo": true,
	"/obsidian":          true,
	"/version":           true,
	"/scan":              true,
	"/options":           true,
}

const httpRPCMaxFile = 25 << 20

var (
	localHTTPMu    sync.RWMutex
	localHTTP      http.Handler
	localHTTPToken string
)

// SetLocalHTTP gives the worker the PC's mobile server handler and its token.
func SetLocalHTTP(h http.Handler, token string) {
	localHTTPMu.Lock()
	defer localHTTPMu.Unlock()
	localHTTP, localHTTPToken = h, token
}

type httpRPCRequest struct {
	Type     string            `json:"type"`
	ID       string            `json:"id"`
	Method   string            `json:"method"`
	Path     string            `json:"path"`
	Query    map[string]string `json:"query,omitempty"`
	Fields   map[string]string `json:"fields,omitempty"`
	FileName string            `json:"file_name,omitempty"`
	FileB64  string            `json:"file_b64,omitempty"`
}

type httpRPCResult struct {
	Type        string `json:"type"`
	ID          string `json:"id"`
	Status      int    `json:"status"`
	ContentType string `json:"content_type,omitempty"`
	BodyB64     string `json:"body_b64,omitempty"`
}

// isHTTPRPC reports whether a client message is an HTTP call rather than a prompt.
func isHTTPRPC(payload []byte) bool {
	var probe struct {
		Type string `json:"type"`
	}
	return json.Unmarshal(payload, &probe) == nil && probe.Type == "http"
}

func serveHTTPRPC(payload []byte) httpRPCResult {
	var req httpRPCRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return httpRPCResult{Type: "http_result", Status: http.StatusBadRequest}
	}
	res := httpRPCResult{Type: "http_result", ID: req.ID}

	localHTTPMu.RLock()
	h, token := localHTTP, localHTTPToken
	localHTTPMu.RUnlock()
	if h == nil {
		res.Status = http.StatusServiceUnavailable
		return res
	}
	if !httpRPCPaths[req.Path] {
		res.Status = http.StatusForbidden
		return res
	}

	method := strings.ToUpper(req.Method)
	if method != http.MethodPost {
		method = http.MethodGet
	}
	var body bytes.Buffer
	contentType := ""
	if method == http.MethodPost {
		file, err := base64.StdEncoding.DecodeString(req.FileB64)
		if err != nil || len(file) > httpRPCMaxFile {
			res.Status = http.StatusRequestEntityTooLarge
			return res
		}
		mw := multipart.NewWriter(&body)
		for k, v := range req.Fields {
			_ = mw.WriteField(k, v)
		}
		if req.FileName != "" {
			fw, err := mw.CreateFormFile("file", req.FileName)
			if err == nil {
				_, _ = fw.Write(file)
			}
		}
		_ = mw.Close()
		contentType = mw.FormDataContentType()
	}

	q := url.Values{}
	for k, v := range req.Query {
		q.Set(k, v)
	}
	target := req.Path
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	httpReq := httptest.NewRequest(method, target, &body)
	httpReq.Header.Set("Authorization", "Bearer "+token)
	if contentType != "" {
		httpReq.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httpReq)

	res.Status = rec.Code
	res.ContentType = rec.Header().Get("Content-Type")
	res.BodyB64 = base64.StdEncoding.EncodeToString(rec.Body.Bytes())
	return res
}
