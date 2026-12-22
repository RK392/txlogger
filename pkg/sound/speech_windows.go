//go:build windows

package sound

import (
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	coinitApartmentThreaded = 0x2
	clsctxAll               = 0x17

	// SAPI 5.4 SPEAKFLAGS
	spfAsync          = 0x01
	spfPurgeBeforeSpk = 0x02
	spfIsNotXML       = 0x10
)

// spVoiceVtbl mirrors the prefix of the ISpVoice COM vtable
// (IUnknown:0..2, ISpNotifySource:3..9, ISpEventSource:10..12, ISpVoice:13..20).
type spVoiceVtbl struct {
	_       [2]uintptr
	release uintptr // index 2: IUnknown::Release
	_       [17]uintptr
	speak   uintptr // index 20: ISpVoice::Speak
}

type spVoiceObj struct {
	vtbl *spVoiceVtbl
}

type winSpeechReq struct {
	text string
	stop bool
}

var (
	winSpeechOnce  sync.Once
	winSpeechReady atomic.Bool
	winSpeechCh    chan winSpeechReq
)

func ensureWinSpeechWorker() {
	winSpeechOnce.Do(func() {
		// Capacity 1 with non-blocking drain enforces latest-wins semantics so
		// callers never block even if COM is still initializing.
		winSpeechCh = make(chan winSpeechReq, 1)
		winSpeechReady.Store(true)
		go runWinSpeechWorker(winSpeechCh)
	})
}

func runWinSpeechWorker(ch <-chan winSpeechReq) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	ole32 := windows.NewLazySystemDLL("ole32.dll")
	coInitEx := ole32.NewProc("CoInitializeEx")
	coCreate := ole32.NewProc("CoCreateInstance")
	coUninit := ole32.NewProc("CoUninitialize")

	hr, _, _ := coInitEx.Call(0, coinitApartmentThreaded)
	// S_OK (0) or S_FALSE (1) both require a matching CoUninitialize.
	if hr == 0 || hr == 1 {
		defer coUninit.Call()
	}

	clsid, err1 := windows.GUIDFromString("{96749377-3391-11D2-9EE3-00C04F797396}") // CLSID_SpVoice
	iid, err2 := windows.GUIDFromString("{6C44DF74-72B9-4992-A1EC-EF996E0422D4}")   // IID_ISpVoice
	if err1 != nil || err2 != nil {
		for range ch {
		}
		return
	}

	var voice *spVoiceObj
	hr, _, _ = coCreate.Call(
		uintptr(unsafe.Pointer(&clsid)),
		0,
		clsctxAll,
		uintptr(unsafe.Pointer(&iid)),
		uintptr(unsafe.Pointer(&voice)),
	)
	if hr != 0 || voice == nil || voice.vtbl == nil {
		for range ch {
		}
		return
	}

	releasePtr := voice.vtbl.release
	speakPtr := voice.vtbl.speak
	defer func() {
		_, _, _ = syscall.SyscallN(releasePtr, uintptr(unsafe.Pointer(voice)))
	}()

	emptyUTF16, _ := windows.UTF16PtrFromString("")

	for req := range ch {
		if req.stop || req.text == "" {
			_, _, _ = syscall.SyscallN(speakPtr, uintptr(unsafe.Pointer(voice)), uintptr(unsafe.Pointer(emptyUTF16)), spfAsync|spfPurgeBeforeSpk, 0)
			continue
		}
		txtPtr, err := windows.UTF16PtrFromString(req.text)
		if err != nil {
			continue
		}
		_, _, _ = syscall.SyscallN(speakPtr, uintptr(unsafe.Pointer(voice)), uintptr(unsafe.Pointer(txtPtr)), spfAsync|spfPurgeBeforeSpk|spfIsNotXML, 0)
	}
}

func enqueueWinSpeech(req winSpeechReq) {
	ensureWinSpeechWorker()
	// Drain any pending older utterance so the latest announcement always wins.
	select {
	case <-winSpeechCh:
	default:
	}
	select {
	case winSpeechCh <- req:
	default:
	}
}

func osSpeak(text string) {
	enqueueWinSpeech(winSpeechReq{text: text})
}

func osStopSpeech() {
	if !winSpeechReady.Load() {
		return
	}
	enqueueWinSpeech(winSpeechReq{stop: true})
}
