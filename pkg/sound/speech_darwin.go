//go:build darwin

package sound

import (
	"context"
	"os/exec"
	"sync"
)

var (
	darwinSpeechMu     sync.Mutex
	darwinSpeechCancel context.CancelFunc
)

func osSpeak(text string) {
	darwinSpeechMu.Lock()
	if darwinSpeechCancel != nil {
		darwinSpeechCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	darwinSpeechCancel = cancel
	darwinSpeechMu.Unlock()

	go func() {
		defer cancel()
		_ = exec.CommandContext(ctx, "say", text).Run()
	}()
}

func osStopSpeech() {
	darwinSpeechMu.Lock()
	if darwinSpeechCancel != nil {
		darwinSpeechCancel()
		darwinSpeechCancel = nil
	}
	darwinSpeechMu.Unlock()
}
