package sound

import "testing"

// Suspend before any sound has played is a no-op: it does not open the audio
// device to suspend it.
func TestSuspendWithoutContext(t *testing.T) {
	if octx != nil {
		t.Fatal("audio context already initialised")
	}
	Suspend()
	if octx != nil {
		t.Fatal("Suspend created an audio context")
	}
}

func TestSpeakAndStopSpeechHooks(t *testing.T) {
	origSpeak := speechSpeakFn
	origStop := speechStopFn
	defer func() {
		speechMu.Lock()
		speechSpeakFn = origSpeak
		speechStopFn = origStop
		speechMu.Unlock()
	}()

	var spoken []string
	stopped := 0
	speechMu.Lock()
	speechSpeakFn = func(text string) { spoken = append(spoken, text) }
	speechStopFn = func() { stopped++ }
	speechMu.Unlock()

	Speak("   ")
	if len(spoken) != 0 {
		t.Fatalf("empty/whitespace Speak should be ignored, got %v", spoken)
	}
	Speak("  Auto tune armed. Target 660.  ")
	if len(spoken) != 1 || spoken[0] != "Auto tune armed. Target 660." {
		t.Fatalf("spoken = %v, want [Auto tune armed. Target 660.]", spoken)
	}
	StopSpeech()
	if stopped != 1 {
		t.Fatalf("stopped = %d, want 1", stopped)
	}
}
