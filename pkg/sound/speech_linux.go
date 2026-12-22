//go:build linux && !android

package sound

import (
	"context"
	"os/exec"
	"sync"
)

var (
	linuxSpeechMu     sync.Mutex
	linuxSpeechCancel context.CancelFunc
	linuxTTSOnce      sync.Once
	linuxTTSBin       string
)

func detectLinuxTTS() string {
	linuxTTSOnce.Do(func() {
		for _, bin := range []string{"spd-say", "espeak-ng", "espeak"} {
			if p, err := exec.LookPath(bin); err == nil {
				linuxTTSBin = p
				return
			}
		}
	})
	return linuxTTSBin
}

func osSpeak(text string) {
	bin := detectLinuxTTS()
	if bin == "" {
		return
	}
	linuxSpeechMu.Lock()
	if linuxSpeechCancel != nil {
		linuxSpeechCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	linuxSpeechCancel = cancel
	linuxSpeechMu.Unlock()

	go func() {
		defer cancel()
		_ = exec.CommandContext(ctx, bin, text).Run()
	}()
}

func osStopSpeech() {
	linuxSpeechMu.Lock()
	if linuxSpeechCancel != nil {
		linuxSpeechCancel()
		linuxSpeechCancel = nil
	}
	linuxSpeechMu.Unlock()
}
