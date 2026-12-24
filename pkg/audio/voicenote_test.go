package audio

import (
	"bytes"
	"context"
	"os/exec"
	"testing"
)

func TestComputeWaveform(t *testing.T) {
	samples := make([]int16, 640)
	for i := range samples {
		if i >= 320 {
			samples[i] = 1000 // second half loud
		}
	}
	w := ComputeWaveform(samples, 64)
	if len(w) != 64 {
		t.Fatalf("len = %d, want 64", len(w))
	}
	if w[0] != 0 || w[63] != 100 {
		t.Fatalf("got first=%d last=%d, want 0 and 100", w[0], w[63])
	}
	if got := ComputeWaveform(nil, 64); len(got) != 64 || got[0] != 0 {
		t.Fatalf("empty input should give 64 zero bars")
	}
	// Fewer samples than bars must not panic.
	_ = ComputeWaveform([]int16{5, 10}, 64)
}

func TestConvertToVoiceNote(t *testing.T) {
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	// Generate a 3 s MP3 tone to stand in for Muse's output.
	cmd := exec.Command(bin, "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=3", "-f", "mp3", "pipe:1")
	mp3, err := cmd.Output()
	if err != nil {
		t.Skipf("ffmpeg cannot make mp3: %v", err)
	}

	note, err := ConvertToVoiceNote(context.Background(), mp3)
	if err != nil {
		t.Fatalf("ConvertToVoiceNote: %v", err)
	}
	if !bytes.HasPrefix(note.Ogg, []byte("OggS")) {
		t.Fatalf("output is not Ogg")
	}
	if !bytes.Contains(note.Ogg[:200], []byte("OpusHead")) {
		t.Fatalf("output is not Opus")
	}
	if note.Seconds != 3 {
		t.Fatalf("seconds = %d, want 3", note.Seconds)
	}
	if len(note.Waveform) != 64 {
		t.Fatalf("waveform len = %d", len(note.Waveform))
	}
}

func TestConvertToVoiceNoteRejectsGarbage(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := ConvertToVoiceNote(context.Background(), []byte("not audio at all")); err == nil {
		t.Fatal("expected error for non-audio input")
	}
}
