//go:build !windows && !darwin && !(linux && !android)

package sound

func osSpeak(string) {}
func osStopSpeech()  {}
