package util

import (
	"fmt"
	"time"
)

const (
	LogErr   = "ERROR"
	LogInfo  = "INFO"
	LogDebug = "DEBUG"
)

const (
	LogLevelErr   = 10
	LogLevelInfo  = 20
	LogLevelDebug = 30
)

var LogLevels = map[string]int{
	LogErr:   LogLevelErr,
	LogInfo:  LogLevelInfo,
	LogDebug: LogLevelDebug,
}

type Logger struct {
	level int
}

func NewLogger(level int) *Logger {
	return &Logger{level: level}
}

func (l *Logger) PrintError(msg string) {
	l.print(LogErr, msg)
}

func (l *Logger) PrintInfo(msg string) {
	if l.level >= LogLevelInfo {
		l.print(LogInfo, msg)
	}
}

func (l *Logger) PrintDebug(msg string) {
	if l.level >= LogLevelDebug {
		l.print(LogDebug, msg)
	}
}

func (l *Logger) print(level, msg string) {
	fmt.Printf("%-7s [%s] %s\n", "["+level+"]", time.Now().Format(time.StampMilli), msg)
}
