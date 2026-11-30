package app

import (
	"fmt"
	"log"
	"math"
	"sync"
	"time"
)

func log10(x float64) float64 { return math.Log10(x) }

// LogLine is one event.
type LogLine struct {
	At    time.Time `json:"at"`
	Level string    `json:"level"`
	Text  string    `json:"text"`
}

// Log is a ring of recent events, also written to the standard logger.
type Log struct {
	mu    sync.Mutex
	lines []LogLine
	max   int
}

// NewLog keeps max lines.
func NewLog(max int) *Log { return &Log{max: max} }

func (l *Log) add(level, f string, args ...any) {
	t := fmt.Sprintf(f, args...)
	log.Printf("%s %s", level, t)
	l.mu.Lock()
	l.lines = append(l.lines, LogLine{At: time.Now(), Level: level, Text: t})
	if len(l.lines) > l.max {
		l.lines = l.lines[len(l.lines)-l.max:]
	}
	l.mu.Unlock()
}

func (l *Log) Infof(f string, a ...any)  { l.add("info", f, a...) }
func (l *Log) Warnf(f string, a ...any)  { l.add("warn", f, a...) }
func (l *Log) Errorf(f string, a ...any) { l.add("error", f, a...) }

// Lines returns the newest n lines, newest first.
func (l *Log) Lines(n int) []LogLine {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []LogLine
	for i := len(l.lines) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, l.lines[i])
	}
	return out
}
