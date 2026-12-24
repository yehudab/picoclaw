package audio

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// VoiceNote is an audio clip encoded the way WhatsApp expects a push-to-talk
// voice message: mono Ogg/Opus, plus the duration and the 64-sample waveform
// that the client draws in the bubble.
type VoiceNote struct {
	Ogg      []byte
	Seconds  uint32
	Waveform []byte
}

// VoiceNoteMimetype is the mimetype WhatsApp requires for PTT voice notes.
const VoiceNoteMimetype = "audio/ogg; codecs=opus"

// waveformSamples is the number of bars WhatsApp renders for a voice note.
const waveformSamples = 64

// pcmSampleRate is the rate used to decode audio for duration and waveform.
const pcmSampleRate = 8000

// ErrFFmpegMissing is returned when ffmpeg is not installed.
var ErrFFmpegMissing = errors.New("ffmpeg not found in PATH")

// ConvertToVoiceNote transcodes any audio ffmpeg understands (MP3, M4A, WAV,
// Ogg...) into a WhatsApp voice note. It needs ffmpeg built with libopus.
func ConvertToVoiceNote(ctx context.Context, input []byte) (*VoiceNote, error) {
	if len(input) == 0 {
		return nil, errors.New("empty audio input")
	}
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		return nil, ErrFFmpegMissing
	}

	dir, err := os.MkdirTemp("", "picoclaw-voicenote-")
	if err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(dir)

	// A file (not stdin) lets ffmpeg seek, which some containers (M4A) need.
	inPath := filepath.Join(dir, "input")
	if err = os.WriteFile(inPath, input, 0o600); err != nil {
		return nil, fmt.Errorf("write temp input: %w", err)
	}

	ogg, err := runFFmpeg(ctx, bin,
		"-i", inPath, "-vn", "-ac", "1", "-ar", "48000",
		"-c:a", "libopus", "-b:a", "32k", "-application", "voip",
		"-map_metadata", "-1", "-f", "ogg", "pipe:1")
	if err != nil {
		return nil, fmt.Errorf("encode opus: %w", err)
	}

	pcm, err := runFFmpeg(ctx, bin,
		"-i", inPath, "-vn", "-ac", "1", "-ar", fmt.Sprint(pcmSampleRate),
		"-f", "s16le", "pipe:1")
	if err != nil {
		return nil, fmt.Errorf("decode pcm: %w", err)
	}

	samples := make([]int16, len(pcm)/2)
	if err = binary.Read(bytes.NewReader(pcm[:len(samples)*2]), binary.LittleEndian, samples); err != nil {
		return nil, fmt.Errorf("read pcm: %w", err)
	}
	if len(samples) == 0 {
		return nil, errors.New("audio contains no samples")
	}

	seconds := uint32(math.Round(float64(len(samples)) / pcmSampleRate))
	if seconds == 0 {
		seconds = 1
	}

	return &VoiceNote{
		Ogg:      ogg,
		Seconds:  seconds,
		Waveform: ComputeWaveform(samples, waveformSamples),
	}, nil
}

func runFFmpeg(ctx context.Context, bin string, args ...string) ([]byte, error) {
	full := append([]string{"-hide_banner", "-loglevel", "error", "-nostdin"}, args...)
	cmd := exec.CommandContext(ctx, bin, full...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, fmt.Errorf("%w: %s", err, msg)
	}
	if stdout.Len() == 0 {
		return nil, errors.New("ffmpeg produced no output")
	}
	return stdout.Bytes(), nil
}

// ComputeWaveform reduces PCM samples to n bars in the range 0..100, scaled
// so the loudest bar is 100. This is the format of AudioMessage.Waveform.
func ComputeWaveform(samples []int16, n int) []byte {
	out := make([]byte, n)
	if len(samples) == 0 || n <= 0 {
		return out
	}

	rms := make([]float64, n)
	maxRMS := 0.0
	for i := range n {
		start := i * len(samples) / n
		end := (i + 1) * len(samples) / n
		if end <= start {
			end = min(start+1, len(samples))
		}
		var sum float64
		for _, s := range samples[start:end] {
			v := float64(s)
			sum += v * v
		}
		rms[i] = math.Sqrt(sum / float64(end-start))
		maxRMS = max(maxRMS, rms[i])
	}
	if maxRMS == 0 {
		return out
	}
	for i, v := range rms {
		out[i] = byte(math.Round(v / maxRMS * 100))
	}
	return out
}
