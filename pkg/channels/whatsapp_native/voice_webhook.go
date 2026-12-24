//go:build whatsapp_native && !mipsle && !netbsd && !(freebsd && arm)

// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package whatsapp

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"

	"github.com/sipeed/picoclaw/pkg/audio"
	"github.com/sipeed/picoclaw/pkg/logger"
)

const (
	voiceWebhookPath = "/webhook/whatsapp/voice"
	// WhatsApp caps voice notes at 16 MB; MP3 input is usually larger than
	// the Opus output, so allow some headroom on the upload.
	voiceWebhookMaxBody = 25 << 20
	// Must finish before the shared server's 30 s write timeout.
	voiceWebhookTimeout = 25 * time.Second
)

// WebhookPath implements channels.WebhookHandler.
func (c *WhatsAppNativeChannel) WebhookPath() string { return voiceWebhookPath }

// ServeHTTP lets an external agent (e.g. Muse) send you a WhatsApp message:
// text, a voice note, or both. Audio becomes a real voice note (Ogg/Opus,
// PTT set, duration and waveform), so it plays inline and CarPlay/Android
// Auto announce it as a voice message instead of a file attachment.
//
// Request (POST, header "Authorization: Bearer <voice_webhook_token>"):
//   - multipart/form-data: optional "file" (audio), "text" and "to";
//   - application/json: {"text": "...", "to": "..."} (text only);
//   - application/x-www-form-urlencoded: text and to fields (text only); or
//   - a raw audio body (audio/* or application/octet-stream) with optional
//     ?to=...&text=... query parameters.
//
// At least one of text and audio is required; only the parts given are sent.
// With both, the text goes first, then the voice note.
// "to" must be one of voice_webhook_to; without it the first entry is used.
func (c *WhatsAppNativeChannel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(c.config.VoiceWebhookToken)
	if token == "" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSONError(w, http.StatusMethodNotAllowed, "use POST")
		return
	}
	if !validWebhookToken(r, token) {
		writeJSONError(w, http.StatusUnauthorized, "invalid or missing token")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, voiceWebhookMaxBody)
	data, to, text, err := parseVoiceRequest(r)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "request too large")
			return
		}
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	jid, err := resolveVoiceRecipient(to, c.config.VoiceWebhookTo)
	if err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), voiceWebhookTimeout)
	defer cancel()

	// Convert before sending anything, so bad audio never leaves the text
	// half-delivered.
	var note *audio.VoiceNote
	if len(data) > 0 {
		note, err = audio.ConvertToVoiceNote(ctx, data)
		if err != nil {
			logger.WarnCF("whatsapp", "Voice webhook: conversion failed", map[string]any{"error": err.Error()})
			status := http.StatusUnprocessableEntity
			if errors.Is(err, audio.ErrFFmpegMissing) {
				status = http.StatusInternalServerError
			}
			writeJSONError(w, status, "audio conversion failed: "+err.Error())
			return
		}
	}

	res, err := c.relayToWhatsApp(ctx, jid, text, note)
	if err != nil {
		logger.WarnCF("whatsapp", "Voice webhook: send failed", map[string]any{
			"error":     err.Error(),
			"text_sent": res.TextID != "",
		})
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":              false,
			"error":           err.Error(),
			"text_message_id": res.TextID,
		})
		return
	}

	out := map[string]any{"ok": true, "to": jid.String()}
	logFields := map[string]any{"to": jid.String()}
	if res.TextID != "" {
		out["text_message_id"] = res.TextID
		logFields["text_message_id"] = res.TextID
	}
	if note != nil {
		out["voice_message_id"] = res.VoiceID
		out["seconds"] = note.Seconds
		logFields["voice_message_id"] = res.VoiceID
		logFields["seconds"] = note.Seconds
		logFields["bytes_in"] = len(data)
		logFields["bytes_ogg"] = len(note.Ogg)
	}
	logger.InfoCF("whatsapp", "Voice webhook: message relayed", logFields)
	writeJSON(w, http.StatusOK, out)
}

type relayResult struct {
	TextID  string
	VoiceID string
}

// relayToWhatsApp sends text (if non-empty) and then the voice note (if
// non-nil). On error, the result still reports what was already sent.
func (c *WhatsAppNativeChannel) relayToWhatsApp(
	ctx context.Context,
	to types.JID,
	text string,
	note *audio.VoiceNote,
) (relayResult, error) {
	var res relayResult
	if !c.IsRunning() {
		return res, errors.New("whatsapp channel not running")
	}
	c.mu.Lock()
	client := c.client
	c.mu.Unlock()
	if client == nil || !client.IsConnected() {
		return res, errors.New("whatsapp not connected")
	}
	if client.Store.ID == nil {
		return res, errors.New("whatsapp not yet paired")
	}

	if text != "" {
		resp, err := client.SendMessage(ctx, to, &waE2E.Message{Conversation: proto.String(text)})
		if err != nil {
			return res, fmt.Errorf("send text: %w", err)
		}
		res.TextID = resp.ID
	}
	if note == nil {
		return res, nil
	}

	up, err := client.Upload(ctx, note.Ogg, whatsmeow.MediaAudio)
	if err != nil {
		return res, fmt.Errorf("upload audio: %w", err)
	}

	msg := &waE2E.Message{
		AudioMessage: &waE2E.AudioMessage{
			URL:               proto.String(up.URL),
			DirectPath:        proto.String(up.DirectPath),
			MediaKey:          up.MediaKey,
			FileEncSHA256:     up.FileEncSHA256,
			FileSHA256:        up.FileSHA256,
			FileLength:        proto.Uint64(up.FileLength),
			Mimetype:          proto.String(audio.VoiceNoteMimetype),
			Seconds:           proto.Uint32(note.Seconds),
			PTT:               proto.Bool(true),
			Waveform:          note.Waveform,
			MediaKeyTimestamp: proto.Int64(time.Now().Unix()),
		},
	}
	resp, err := client.SendMessage(ctx, to, msg)
	if err != nil {
		return res, fmt.Errorf("send voice note: %w", err)
	}
	res.VoiceID = resp.ID
	return res, nil
}

func validWebhookToken(r *http.Request, want string) bool {
	got := ""
	if auth := r.Header.Get("Authorization"); auth != "" {
		if after, ok := strings.CutPrefix(auth, "Bearer "); ok {
			got = strings.TrimSpace(after)
		}
	}
	if got == "" {
		got = strings.TrimSpace(r.Header.Get("X-Webhook-Token"))
	}
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// errNothingToSend is returned when a request has neither text nor audio.
var errNothingToSend = errors.New("nothing to send: provide text, an audio file, or both")

// parseVoiceRequest extracts the optional audio bytes and to/text fields.
// At least one of audio and text must be present.
func parseVoiceRequest(r *http.Request) (data []byte, to, text string, err error) {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))

	switch {
	case mediaType == "multipart/form-data":
		if err = r.ParseMultipartForm(8 << 20); err != nil {
			return nil, "", "", fmt.Errorf("parse multipart: %w", err)
		}
		defer r.MultipartForm.RemoveAll() //nolint:errcheck
		f, _, ferr := r.FormFile("file")
		if errors.Is(ferr, http.ErrMissingFile) {
			f, _, ferr = r.FormFile("audio")
		}
		switch {
		case ferr == nil:
			defer f.Close()
			if data, err = io.ReadAll(f); err != nil {
				return nil, "", "", fmt.Errorf("read audio: %w", err)
			}
		case !errors.Is(ferr, http.ErrMissingFile):
			return nil, "", "", fmt.Errorf("read audio field: %w", ferr)
		}
		to, text = r.FormValue("to"), r.FormValue("text")

	case mediaType == "application/json":
		var body struct {
			To   string `json:"to"`
			Text string `json:"text"`
		}
		if err = json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, "", "", fmt.Errorf("parse json: %w", err)
		}
		to, text = body.To, body.Text

	case mediaType == "application/x-www-form-urlencoded":
		if err = r.ParseForm(); err != nil {
			return nil, "", "", fmt.Errorf("parse form: %w", err)
		}
		to, text = r.FormValue("to"), r.FormValue("text")

	case mediaType == "" || strings.HasPrefix(mediaType, "audio/") ||
		mediaType == "application/octet-stream":
		var buf bytes.Buffer
		if _, err = io.Copy(&buf, r.Body); err != nil {
			return nil, "", "", fmt.Errorf("read audio: %w", err)
		}
		data = buf.Bytes()
		to, text = r.URL.Query().Get("to"), r.URL.Query().Get("text")

	default:
		return nil, "", "", fmt.Errorf("unsupported content type %q", mediaType)
	}

	text = strings.TrimSpace(text)
	if len(data) == 0 && text == "" {
		return nil, "", "", errNothingToSend
	}
	return data, strings.TrimSpace(to), text, nil
}

// resolveVoiceRecipient picks the target chat. The webhook may only send to
// configured recipients so a leaked token cannot message arbitrary numbers.
func resolveVoiceRecipient(to string, allowed []string) (types.JID, error) {
	if len(allowed) == 0 {
		return types.JID{}, errors.New("no recipients configured (voice_webhook_to)")
	}
	if to == "" {
		return parseJID(normalizePhone(allowed[0]))
	}
	want, err := parseJID(normalizePhone(to))
	if err != nil {
		return types.JID{}, fmt.Errorf("invalid recipient: %w", err)
	}
	for _, a := range allowed {
		jid, err := parseJID(normalizePhone(a))
		if err == nil && jid.User == want.User && jid.Server == want.Server {
			return jid, nil
		}
	}
	return types.JID{}, errors.New("recipient not allowed")
}

// normalizePhone strips "+", spaces and dashes from bare phone numbers so
// "+972 50-123-4567" and "972501234567" compare equal. JIDs are untouched.
func normalizePhone(s string) string {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "@") {
		return s
	}
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"ok": false, "error": msg})
}
