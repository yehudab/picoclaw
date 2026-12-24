//go:build whatsapp_native && !mipsle && !netbsd && !(freebsd && arm)

package whatsapp

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sipeed/picoclaw/pkg/config"
)

func TestResolveVoiceRecipient(t *testing.T) {
	allowed := []string{"+972 50-123-4567", "123456789@lid"}

	jid, err := resolveVoiceRecipient("", allowed)
	if err != nil || jid.String() != "972501234567@s.whatsapp.net" {
		t.Fatalf("default: got %v, %v", jid, err)
	}
	if jid, err = resolveVoiceRecipient("972501234567", allowed); err != nil || jid.User != "972501234567" {
		t.Fatalf("explicit phone: got %v, %v", jid, err)
	}
	if _, err = resolveVoiceRecipient("123456789@lid", allowed); err != nil {
		t.Fatalf("explicit lid: %v", err)
	}
	if _, err = resolveVoiceRecipient("15550001111", allowed); err == nil {
		t.Fatal("unlisted recipient must be rejected")
	}
	if _, err = resolveVoiceRecipient("", nil); err == nil {
		t.Fatal("no recipients configured must be an error")
	}
}

func TestValidWebhookToken(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	if validWebhookToken(r, "s3cret") {
		t.Fatal("missing token accepted")
	}
	r.Header.Set("Authorization", "Bearer s3cret")
	if !validWebhookToken(r, "s3cret") {
		t.Fatal("bearer token rejected")
	}
	r.Header.Set("Authorization", "Bearer wrong")
	if validWebhookToken(r, "s3cret") {
		t.Fatal("wrong token accepted")
	}
	r.Header.Del("Authorization")
	r.Header.Set("X-Webhook-Token", "s3cret")
	if !validWebhookToken(r, "s3cret") {
		t.Fatal("X-Webhook-Token rejected")
	}
}

func multipartRequest(t *testing.T, audio []byte, fields map[string]string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if audio != nil {
		fw, _ := mw.CreateFormFile("file", "msg.mp3")
		fw.Write(audio)
	}
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	mw.Close()
	r := httptest.NewRequest(http.MethodPost, "/", &body)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	return r
}

func TestParseVoiceRequest(t *testing.T) {
	raw := func(ct, target, body string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		return r
	}
	tests := []struct {
		name      string
		req       *http.Request
		wantAudio string
		wantText  string
		wantTo    string
		wantErr   bool
	}{
		{"multipart both", multipartRequest(t, []byte("ID3fake"), map[string]string{"text": "hello", "to": "972501234567"}), "ID3fake", "hello", "972501234567", false},
		{"multipart audio only", multipartRequest(t, []byte("ID3fake"), nil), "ID3fake", "", "", false},
		{"multipart text only", multipartRequest(t, nil, map[string]string{"text": "hello"}), "", "hello", "", false},
		{"multipart nothing", multipartRequest(t, nil, map[string]string{"to": "1"}), "", "", "", true},
		{"multipart whitespace text only", multipartRequest(t, nil, map[string]string{"text": "  "}), "", "", "", true},
		{"json text only", raw("application/json", "/", `{"text":"hello","to":"1"}`), "", "hello", "1", false},
		{"json empty", raw("application/json", "/", `{}`), "", "", "", true},
		{"json invalid", raw("application/json", "/", `{`), "", "", "", true},
		{"urlencoded text only", raw("application/x-www-form-urlencoded", "/", "text=hello&to=1"), "", "hello", "1", false},
		{"raw audio only", raw("audio/mpeg", "/", "ID3fake"), "ID3fake", "", "", false},
		{"raw audio and query text", raw("audio/mpeg", "/?to=1&text=hi", "ID3fake"), "ID3fake", "hi", "1", false},
		{"query text only, empty body", raw("", "/?text=hi", ""), "", "hi", "", false},
		{"empty request", raw("", "/", ""), "", "", "", true},
		{"unsupported type", raw("text/html", "/", "<p>"), "", "", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, to, text, err := parseVoiceRequest(tt.req)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got audio=%q text=%q", data, text)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if string(data) != tt.wantAudio || text != tt.wantText || to != tt.wantTo {
				t.Fatalf("got audio=%q text=%q to=%q", data, text, to)
			}
		})
	}
}

func TestServeHTTPGuards(t *testing.T) {
	c := &WhatsAppNativeChannel{config: config.WhatsAppConfig{}}
	rec := httptest.NewRecorder()
	c.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, voiceWebhookPath, nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("disabled webhook: code %d, want 404", rec.Code)
	}

	c.config.VoiceWebhookToken = "s3cret"
	rec = httptest.NewRecorder()
	c.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, voiceWebhookPath, nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: code %d, want 405", rec.Code)
	}

	rec = httptest.NewRecorder()
	c.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, voiceWebhookPath, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: code %d, want 401", rec.Code)
	}
}

// A text-only request must get past parsing and conversion and reach the
// send step (which fails here only because the channel is not started).
func TestServeHTTPTextOnlySkipsAudio(t *testing.T) {
	cfg := config.WhatsAppConfig{
		VoiceWebhookToken: "s3cret",
		VoiceWebhookTo:    config.FlexibleStringSlice{"972501234567"},
	}
	ch, err := NewWhatsAppNativeChannel(cfg, nil, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := ch.(*WhatsAppNativeChannel)

	r := httptest.NewRequest(http.MethodPost, voiceWebhookPath, strings.NewReader(`{"text":"hello"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer s3cret")
	rec := httptest.NewRecorder()
	c.ServeHTTP(rec, r)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "not running") {
		t.Fatalf("code %d body %s; want 502 not running", rec.Code, rec.Body.String())
	}

	r = httptest.NewRequest(http.MethodPost, voiceWebhookPath, strings.NewReader(`{}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer s3cret")
	rec = httptest.NewRecorder()
	c.ServeHTTP(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty request: code %d, want 400", rec.Code)
	}
}
