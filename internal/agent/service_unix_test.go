//go:build !windows

package agent

import (
	"encoding/xml"
	"strings"
	"testing"
)

func TestLaunchdPlistEscapesPath(t *testing.T) {
	path := `/Users/a&b/<x>/agent.json`
	var doc struct {
		Strings []string `xml:"dict>array>string"`
	}
	if err := xml.Unmarshal([]byte(launchdPlistFor(path)), &doc); err != nil {
		t.Fatalf("plist is not valid XML: %v", err)
	}
	want := []string{installedBinary, "run", "--config", path, "--log", launchdLog}
	if strings.Join(doc.Strings, "|") != strings.Join(want, "|") {
		t.Fatalf("arguments %q, want %q", doc.Strings, want)
	}
}

func TestSystemdUnit(t *testing.T) {
	unit := systemdUnitFor(`/etc/mon "x"%/agent.json`)
	for _, want := range []string{
		`ExecStart=/usr/local/bin/monitoring-agent run --config "/etc/mon \"x\"%%/agent.json"`,
		`ReadWritePaths="/etc/mon \"x\"%%"`,
		"After=network-online.target time-sync.target docker.service",
		"StartLimitBurst=20",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit lacks %q:\n%s", want, unit)
		}
	}
}
