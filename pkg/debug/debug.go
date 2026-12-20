package debug

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/roffe/txlogger/pkg/common"
)

var (
	mu       sync.Mutex
	initOnce sync.Once
	fh       *os.File
)

func openFile() {
	dir := common.GetCustomSettingsDir()
	if dir == "" {
		var err error
		dir, err = os.UserHomeDir()
		if err != nil {
			log.Printf("error getting user home dir: %v", err)
		} else {
			dir = filepath.Join(dir, "txlogger")
		}
	}
	var err error
	fh, err = os.OpenFile(filepath.Join(dir, "txlogger.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		log.Printf("error opening file: %v", err)
	}
}

func start() {
	mu.Lock()
	defer mu.Unlock()
	openFile()
}

// Reopen closes the current debug log file (if open) and opens txlogger.log
// in the currently configured settings folder.
func Reopen() {
	mu.Lock()
	defer mu.Unlock()
	if fh != nil {
		fh.Sync()
		fh.Close()
		fh = nil
	}
	initOnce.Do(func() {})
	openFile()
}

func Log(msg string) {
	initOnce.Do(start)
	timeStr := time.Now().Format("2006/01/02 15:04:05.000")
	_, fullPath, line, ok := runtime.Caller(1)
	filename := filepath.Base(fullPath)
	if ok {
		LogRaw(fmt.Sprintf("%s %s:%d %s", timeStr, filename, line, msg))
	} else {
		LogRaw(timeStr + " " + msg)
	}
}

func LogDepth(depth int, msg string) {
	initOnce.Do(start)
	timeStr := time.Now().Format("2006/01/02 15:04:05.000")
	_, fullPath, line, ok := runtime.Caller(depth)
	filename := filepath.Base(fullPath)
	if ok {
		LogRaw(fmt.Sprintf("%s %s:%d %s", timeStr, filename, line, msg))
	} else {
		LogRaw(timeStr + " " + msg)
	}
}

func LogRaw(msg string) {
	mu.Lock()
	f := fh
	if f == nil {
		mu.Unlock()
		log.Println("debug file not open")
		return
	}
	f.WriteString(msg + "\n")
	mu.Unlock()
	fmt.Println(msg)
}

func Close() {
	mu.Lock()
	defer mu.Unlock()
	if fh != nil {
		fh.Sync()
		fh.Close()
		fh = nil
	}
}
