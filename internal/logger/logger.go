package logger

import (
	"fmt"
	"log"
	"os"
	"sync/atomic"
)

var (
	enabled atomic.Bool
	file    *os.File
	l       *log.Logger
)

// Init enables debug logging to the given file path.
// Call once from main before starting the TUI.
func Init(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return fmt.Errorf("opening debug log %s: %w", path, err)
	}
	file = f
	l = log.New(f, "", log.Ltime|log.Lmicroseconds)
	enabled.Store(true)
	return nil
}

// Close flushes and closes the log file.
func Close() {
	if file != nil {
		file.Sync()
		file.Close()
	}
}

// Debug writes a formatted message to the debug log if enabled.
func Debug(format string, args ...any) {
	if !enabled.Load() {
		return
	}
	l.Printf(format, args...)
}
