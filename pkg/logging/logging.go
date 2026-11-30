// Package logging provides the process-wide log level used by uulink.
package logging

import (
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"
)

// Entry represents a structured log line captured by the in-memory ring buffer
// and broadcast to live dashboard subscribers.
type Entry struct {
	ID        uint64 `json:"id"`
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"`
	Message   string `json:"message"`
}

const maxHistoryEntries = 500

var (
	historyMu   sync.RWMutex
	historyBuf  []Entry
	nextEntryID atomic.Uint64
	subsMu      sync.Mutex
	subscribers = map[chan Entry]struct{}{}
)

// Recent returns up to limit most recent log entries in chronological order.
func Recent(limit int) []Entry {
	historyMu.RLock()
	defer historyMu.RUnlock()
	if len(historyBuf) == 0 {
		return []Entry{}
	}
	if limit <= 0 || limit >= len(historyBuf) {
		out := make([]Entry, len(historyBuf))
		copy(out, historyBuf)
		return out
	}
	start := len(historyBuf) - limit
	out := make([]Entry, limit)
	copy(out, historyBuf[start:])
	return out
}

// Subscribe registers a channel to receive live log entries and returns an
// unsubscribe function. Slow subscribers drop messages rather than blocking.
func Subscribe(bufferSize int) (<-chan Entry, func()) {
	if bufferSize <= 0 {
		bufferSize = 64
	}
	ch := make(chan Entry, bufferSize)
	subsMu.Lock()
	subscribers[ch] = struct{}{}
	subsMu.Unlock()
	return ch, func() {
		subsMu.Lock()
		if _, ok := subscribers[ch]; ok {
			delete(subscribers, ch)
			close(ch)
		}
		subsMu.Unlock()
	}
}

func recordEntry(level Level, msg string) {
	entry := Entry{
		ID:        nextEntryID.Add(1),
		Timestamp: time.Now().Format(time.RFC3339),
		Level:     level.String(),
		Message:   msg,
	}
	historyMu.Lock()
	if len(historyBuf) >= maxHistoryEntries {
		copy(historyBuf, historyBuf[1:])
		historyBuf[len(historyBuf)-1] = entry
	} else {
		historyBuf = append(historyBuf, entry)
	}
	historyMu.Unlock()

	subsMu.Lock()
	for ch := range subscribers {
		select {
		case ch <- entry:
		default:
		}
	}
	subsMu.Unlock()
}

// Level is the severity of a log message.
type Level int32

const (
	// LevelDebug is used for protocol details needed to diagnose negotiation
	// and forwarding behavior.
	LevelDebug Level = iota
	// LevelInfo is the default level for connection and mapping status.
	LevelInfo
	// LevelWarn is used for recoverable or degraded conditions.
	LevelWarn
	// LevelError is used for failures that interrupt a connection or stream.
	LevelError
)

var currentLevel atomic.Int32

func init() {
	currentLevel.Store(int32(LevelInfo))
}

// SetLevel changes the process-wide log level.
func SetLevel(level Level) {
	currentLevel.Store(int32(level))
}

// CurrentLevel returns the process-wide log level.
func CurrentLevel() Level {
	return Level(currentLevel.Load())
}

// ParseLevel converts a CLI log-level name.
func ParseLevel(value string) (Level, error) {
	switch value {
	case "debug":
		return LevelDebug, nil
	case "info":
		return LevelInfo, nil
	case "warn":
		return LevelWarn, nil
	case "error":
		return LevelError, nil
	default:
		return LevelInfo, fmt.Errorf("invalid log level %q", value)
	}
}

func enabled(level Level) bool {
	return Level(currentLevel.Load()) <= level
}

func emit(level Level, format string, args ...any) {
	if !enabled(level) {
		return
	}
	msg := fmt.Sprintf(format, args...)
	recordEntry(level, msg)
	log.Printf("%s %s", level.String(), msg)
}

// Debugf logs a debug-level message.
func Debugf(format string, args ...any) {
	emit(LevelDebug, format, args...)
}

// Infof logs an info-level message.
func Infof(format string, args ...any) {
	emit(LevelInfo, format, args...)
}

// Warnf logs a warning-level message.
func Warnf(format string, args ...any) {
	emit(LevelWarn, format, args...)
}

// Errorf logs an error-level message.
func Errorf(format string, args ...any) {
	emit(LevelError, format, args...)
}

func (l Level) String() string {
	switch l {
	case LevelDebug:
		return "DEBUG"
	case LevelInfo:
		return "INFO"
	case LevelWarn:
		return "WARN"
	case LevelError:
		return "ERROR"
	default:
		return "INFO"
	}
}
