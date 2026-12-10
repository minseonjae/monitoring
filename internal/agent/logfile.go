package agent

import (
	"os"
	"runtime/debug"
	"sync"
)

// LogMaxBytes is where a LogFile starts over; with the one kept .old file
// the log never takes more than about twice this.
const LogMaxBytes = 5 << 20

// LogFile is an append-only log that is renamed to <path>.old (replacing
// the previous one) when the next write would pass max bytes. It is used
// where nothing else rotates the agent's log: the Windows service and the
// macOS launchd job. A crash loop or a repeating error can then not fill
// the disk.
type LogFile struct {
	mu    sync.Mutex
	path  string
	max   int64
	f     *os.File
	size  int64
	crash bool // Go's crash traces follow the live file (FollowCrashes)
}

func OpenLogFile(path string, max int64) (*LogFile, error) {
	l := &LogFile{path: path, max: max}
	if err := l.open(0); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *LogFile) open(flag int) error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND|flag, 0o600)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	l.f, l.size = f, fi.Size()
	l.setCrashOutput()
	return nil
}

// FollowCrashes sends Go's panic and fatal-error traces to the live log
// file too, also after it was rotated. They go to stderr otherwise, which
// under launchd is this path as opened at start (after two rotations a
// deleted file) and under the Windows service nowhere.
func (l *LogFile) FollowCrashes() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.crash = true
	l.setCrashOutput()
}

func (l *LogFile) setCrashOutput() {
	if !l.crash || l.f == nil {
		return
	}
	f := l.f
	// Still the file stderr writes to (before the first rotation): the
	// trace would appear twice.
	if a, err := os.Stderr.Stat(); err == nil {
		if b, err := f.Stat(); err == nil && os.SameFile(a, b) {
			f = nil
		}
	}
	_ = debug.SetCrashOutput(f, debug.CrashOptions{}) // keeps its own copy of the fd
}

func (l *LogFile) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil && l.size > 0 && l.size+int64(len(p)) > l.max {
		l.rotate()
	}
	if l.f == nil && l.open(0) != nil {
		return len(p), nil // nowhere to log: drop rather than fail the caller
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err
}

func (l *LogFile) rotate() {
	l.f.Close()
	l.f = nil
	if os.Rename(l.path, l.path+".old") != nil {
		// Renaming can fail on Windows while another program has the file
		// open; start it over instead so it stays bounded.
		_ = l.open(os.O_TRUNC)
		return
	}
	_ = l.open(0)
}

func (l *LogFile) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}
