package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLogFileRotates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.log")
	if err := os.WriteFile(path, []byte(strings.Repeat("o", 150)), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := OpenLogFile(path, 130)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	line := []byte(strings.Repeat("x", 59) + "\n")
	for range 3 {
		if _, err := l.Write(line); err != nil {
			t.Fatal(err)
		}
	}
	// Already over the limit at start: rotated on the first write, and
	// again on the third (3 x 60 > 130).
	old, _ := os.ReadFile(path + ".old")
	cur, _ := os.ReadFile(path)
	if string(old) != string(line)+string(line) || string(cur) != string(line) {
		t.Fatalf("old %q\ncur %q", old, cur)
	}
}

// A crash after two rotations still lands in the live log file (under
// launchd, stderr points at the file as first opened, deleted by then).
func TestLogFileCrashOutputFollowsRotation(t *testing.T) {
	if p := os.Getenv("AGENT_LOG_CRASH"); p != "" {
		l, err := OpenLogFile(p, 100)
		if err != nil {
			t.Fatal(err)
		}
		l.FollowCrashes()
		for range 3 { // rotates on the second and third write
			l.Write([]byte(strings.Repeat("x", 59) + "\n"))
		}
		panic("crash-marker-7d1f")
	}
	path := filepath.Join(t.TempDir(), "agent.log")
	cmd := exec.Command(os.Args[0], "-test.run=^TestLogFileCrashOutputFollowsRotation$", "-test.count=1")
	cmd.Env = append(os.Environ(), "AGENT_LOG_CRASH="+path)
	if err := cmd.Run(); err == nil {
		t.Fatal("the child did not crash")
	}
	cur, _ := os.ReadFile(path)
	if !strings.Contains(string(cur), "crash-marker-7d1f") {
		t.Fatalf("crash trace not in the live log:\n%s", cur)
	}
}
