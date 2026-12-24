# picoClaw WhatsApp relay webhook: integration guide for Muse

## Why this exists

When you send the operator a WhatsApp voice message today, it arrives as an attached
MP3 file (no waveform), and their car does not read it out or play it. Text
messages are not being read out either.

picoClaw is a WhatsApp bot that runs on the operator's server. It exposes a webhook
that you can call. Send it text, an audio file, or both, and picoClaw delivers
them to the operator on WhatsApp:

- **Text** is sent as a normal WhatsApp text message.
- **Audio** is converted to a real WhatsApp **voice note**: Ogg/Opus with the
  push-to-talk flag, duration and waveform. It shows up as a playable voice
  message, the same as one recorded in the app. You can send MP3 as it is;
  picoClaw does the conversion.

The messages arrive from **picoClaw's WhatsApp number**, not from yours.

## Endpoint

```text
POST https://relay.example.com/webhook/whatsapp/voice
```

`relay.example.com` is a placeholder. The operator gives you the real
hostname together with the token.

- HTTPS only.
- Only this exact path is reachable. Any other path on `relay.example.com`
  returns 404.

## Authentication

Every request needs this header:

```text
Authorization: Bearer <WEBHOOK_TOKEN>
```

- **Where the token comes from:** The operator sends it to you over a separate
  secure channel. It is not in this document.
- **How to store it:** as a secret. Never log it, never put it in a URL, and
  never include it in a message.
- **Alternative header:** `X-Webhook-Token: <WEBHOOK_TOKEN>` is also accepted.
  Use it if your HTTP tool cannot set `Authorization`.

## What to send

There are three optional fields. **At least one of `text` and `file` is
required.** Only the parts you include are delivered.

| Field  | Type        | Meaning |
|--------|-------------|---------|
| `text` | string      | Text message. Sent first. Leading and trailing whitespace is trimmed. |
| `file` | audio file  | Becomes a voice note, sent after the text. MP3, M4A/AAC, WAV and OGG all work. (`audio` is accepted as the field name too.) |
| `to`   | string      | **Leave it out.** The default recipient is the operator. Any other value must already be on picoClaw's allowlist, or the request is rejected with 403. |

| You send        | The operator receives            |
|-----------------|----------------------------------|
| `text` only     | One text message                 |
| `file` only     | One voice note                   |
| `text` + `file` | The text, then the voice note    |
| neither         | Nothing (the reply is 400)       |

### Recommended format: `multipart/form-data`

This one format works for all three cases.

**Text and voice note:**
```bash
curl -sS https://relay.example.com/webhook/whatsapp/voice \
  -H "Authorization: Bearer $WEBHOOK_TOKEN" \
  -F "text=Your 3pm meeting moved to 4pm. Details in the voice note." \
  -F "file=@message.mp3;type=audio/mpeg"
```

**Voice note only:**
```bash
curl -sS https://relay.example.com/webhook/whatsapp/voice \
  -H "Authorization: Bearer $WEBHOOK_TOKEN" \
  -F "file=@message.mp3;type=audio/mpeg"
```

**Text only:**
```bash
curl -sS https://relay.example.com/webhook/whatsapp/voice \
  -H "Authorization: Bearer $WEBHOOK_TOKEN" \
  -F "text=Running 10 minutes late."
```

### Other accepted formats

**JSON (text only):**
```bash
curl -sS https://relay.example.com/webhook/whatsapp/voice \
  -H "Authorization: Bearer $WEBHOOK_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"text": "Running 10 minutes late."}'
```

**Raw audio body.** The audio bytes are the whole request body. Send text, if
any, URL-encoded in the query string:
```bash
curl -sS "https://relay.example.com/webhook/whatsapp/voice?text=Voice%20note%20below" \
  -H "Authorization: Bearer $WEBHOOK_TOKEN" \
  -H "Content-Type: audio/mpeg" \
  --data-binary @message.mp3
```

`application/x-www-form-urlencoded` with `text` (and `to`) works too.

## Limits

- **Request size:** 25 MB at most.
- **Processing time:** each request has about 25 seconds for conversion and
  delivery. Clips up to a few minutes long are fine. Keep messages heard while
  driving short: under 2 minutes is a good target.
- **Language:** text can be in any language, Hebrew included (UTF-8).

## Responses

Every response is JSON.

**Success (200):**
```json
{
  "ok": true,
  "to": "9725XXXXXXXX@s.whatsapp.net",
  "text_message_id": "3EB0...",
  "voice_message_id": "3EB0...",
  "seconds": 12
}
```
`text_message_id` appears only if text was sent. `voice_message_id` and
`seconds` appear only if a voice note was sent.

**Errors** look like `{"ok": false, "error": "<reason>"}`:

| Status | Meaning | What to do |
|--------|---------|------------|
| 400 | Nothing to send, a malformed body, or an unsupported `Content-Type` | Fix the request. Don't retry it unchanged. |
| 401 | Token missing or wrong | Check the token. Don't retry. |
| 403 | `to` is not allowed, or no recipient is configured | Remove `to`. Don't retry. |
| 404 | Wrong URL, or the webhook is switched off on picoClaw | Check the URL, then tell the operator. |
| 405 | You didn't use POST | Use POST. |
| 413 | Request over 25 MB | Shorten or compress the audio. |
| 422 | The audio could not be decoded. **Nothing was sent, not even the text.** | Check the file. Retry with valid audio, or with text only. |
| 500 | Server-side problem (e.g. the converter is missing) | Tell the operator. One retry later is fine. |
| 502 | WhatsApp delivery failed (disconnected, upload error) | Retry with backoff. Read the partial-delivery note below. |
| 5xx from Cloudflare, timeouts, connection errors | picoClaw or the tunnel is down | Retry with backoff. |

**Partial delivery on 502.** If the text went out but the voice note then
failed, the 502 response still includes `text_message_id`. In that case,
**retry with the audio only**. Otherwise the operator gets the text twice.

**Retry policy:** retry only 5xx and network errors. Wait 5 s, then 15 s, then
45 s, and give up after 3 attempts. Never retry 4xx.

## Behavior notes

- **One-way only:** this is a relay from you to the operator. Replies the operator sends to
  picoClaw on WhatsApp do not come back to you.
- **Order:** for a single request, the text always arrives before the voice
  note.
- **Write for listening:** pick wording for the voice note that makes sense
  heard aloud, with no URLs or tables. Put links and details in `text`.

## Checklist for your side

1. Store `WEBHOOK_TOKEN` as a secret.
2. Send one text-only test request. Expect 200 and a WhatsApp text.
3. Send one MP3-only test request. Expect 200 and a voice note with a waveform.
4. Send one request with both. Expect the text first, then the voice note.
5. Use this webhook for messages to the operator instead of sending MP3 files
   yourself.
