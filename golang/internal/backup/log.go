package backup

import (
	"fmt"
	"os"
	"sync"
	"time"
)

// Logger mirrors the original shell logger: every line is written to the run
// log file (when opened) and INFO goes to stdout, WARN/ERROR go to stderr.
type Logger struct {
	mu        sync.Mutex
	quiet     bool
	file      *os.File
	path      string
	lastError string
	warnedLog bool
}

func NewLogger(quiet bool) *Logger {
	return &Logger{quiet: quiet}
}

func tsNow() string {
	return time.Now().Format("20060102_150405")
}

func (l *Logger) setLogFile(path string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	l.file = f
	l.path = path
	return nil
}

func (l *Logger) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
}

func (l *Logger) logLine(level, msg string) {
	line := fmt.Sprintf("[%s] [%s] %s\n", tsNow(), level, msg)
	l.mu.Lock()
	if level == "ERROR" {
		l.lastError = msg
	}
	if l.file != nil {
		if _, err := l.file.WriteString(line); err != nil && !l.warnedLog {
			l.warnedLog = true
			fmt.Fprintf(os.Stderr, "warning: cannot write log file: %s\n", l.path)
		}
	}
	l.mu.Unlock()
	if level == "INFO" {
		if !l.quiet {
			fmt.Fprint(os.Stdout, line)
		}
	} else {
		fmt.Fprint(os.Stderr, line)
	}
}

func (l *Logger) Infof(format string, args ...any)  { l.logLine("INFO", fmt.Sprintf(format, args...)) }
func (l *Logger) Warnf(format string, args ...any)  { l.logLine("WARN", fmt.Sprintf(format, args...)) }
func (l *Logger) Errorf(format string, args ...any) { l.logLine("ERROR", fmt.Sprintf(format, args...)) }

func (l *Logger) LastError() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lastError
}

// rawWrite appends unformatted subprocess output to the run log, matching the
// shell behaviour where hook/service stdout+stderr is tee'd into the log file.
func (l *Logger) rawWrite(p []byte) {
	if len(p) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return
	}
	if _, err := l.file.Write(p); err != nil && !l.warnedLog {
		l.warnedLog = true
		fmt.Fprintf(os.Stderr, "warning: cannot write log file: %s\n", l.path)
	}
}

// tailWriter streams subprocess output to the log file and keeps the last
// maxLines complete lines so a failure can echo them to stderr.
type tailWriter struct {
	log      *Logger
	maxLines int
	buf      []byte
	tail     []string
}

func newTailWriter(log *Logger, maxLines int) *tailWriter {
	return &tailWriter{log: log, maxLines: maxLines}
}

func (w *tailWriter) Write(p []byte) (int, error) {
	w.log.rawWrite(p)
	w.buf = append(w.buf, p...)
	for {
		idx := -1
		for i, b := range w.buf {
			if b == '\n' {
				idx = i
				break
			}
		}
		if idx < 0 {
			break
		}
		line := string(w.buf[:idx])
		line = trimCR(line)
		w.appendLine(line)
		w.buf = w.buf[idx+1:]
	}
	return len(p), nil
}

func (w *tailWriter) appendLine(line string) {
	w.tail = append(w.tail, line)
	if len(w.tail) > w.maxLines {
		w.tail = w.tail[len(w.tail)-w.maxLines:]
	}
}

func (w *tailWriter) Lines() []string {
	if len(w.buf) > 0 {
		w.appendLine(trimCR(string(w.buf)))
		w.buf = nil
	}
	out := make([]string, len(w.tail))
	copy(out, w.tail)
	return out
}

func trimCR(s string) string {
	if len(s) > 0 && s[len(s)-1] == '\r' {
		return s[:len(s)-1]
	}
	return s
}
