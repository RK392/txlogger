package sound

import (
	"strings"
	"sync"
)

// speechBackend is implemented per-OS (SAPI COM on Windows, say on macOS,
// spd-say/espeak-ng on Linux, no-op elsewhere). Overridable in tests.
var (
	speechMu      sync.Mutex
	speechSpeakFn = osSpeak
	speechStopFn  = osStopSpeech
)

// Speak synthesizes text via the host OS text-to-speech engine asynchronously.
// Any utterance currently in progress is interrupted (latest-wins) so status
// announcements never queue up or lag behind live state transitions.
func Speak(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	speechMu.Lock()
	fn := speechSpeakFn
	speechMu.Unlock()
	if fn != nil {
		fn(text)
	}
}

// StopSpeech immediately interrupts any in-progress speech synthesis.
func StopSpeech() {
	speechMu.Lock()
	fn := speechStopFn
	speechMu.Unlock()
	if fn != nil {
		fn()
	}
}
