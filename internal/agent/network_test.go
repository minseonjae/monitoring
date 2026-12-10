package agent

import "testing"

func TestNICDevicesVirtual(t *testing.T) {
	stats := 0
	has := map[string]bool{"eth0": true, "eth1": true, "wlan0": true}
	dev := func(n string) bool { stats++; return has[n] }

	var d nicDevices
	names := []string{"lo", "eth0", "eth1", "bond0", "br0", "vmbr0", "eth0.100", "fwbr100i0", "wlan0", "docker0", "veth12ab"}
	d.update(names, dev)
	for n, want := range map[string]bool{
		"eth0": false, "eth1": false, "wlan0": false, // bond slaves and Wi-Fi count
		"bond0": true, "br0": true, "vmbr0": true, "eth0.100": true, "fwbr100i0": true,
		"docker0": true, "veth12ab": true, "lo": true,
	} {
		if got := d.virtual(n); got != want {
			t.Errorf("virtual(%s) = %v, want %v", n, got, want)
		}
	}

	// Known names are not stat'ed again; vanished names are forgotten.
	stats = 0
	d.update([]string{"eth0", "wlan0", "veth99"}, dev)
	if stats != 1 || len(d.has) != 3 {
		t.Errorf("second update: %d stats, cache %v", stats, d.has)
	}

	// LXC guest: no NIC has a device, so names decide and eth0 counts.
	var g nicDevices
	g.update([]string{"lo", "eth0"}, func(string) bool { return false })
	if g.virtual("eth0") || !g.virtual("lo") {
		t.Errorf("guest: eth0 %v lo %v", g.virtual("eth0"), g.virtual("lo"))
	}

	// macOS/Windows: the zero value goes by name only.
	var z nicDevices
	if z.virtual("en0") || !z.virtual("utun3") || !z.virtual("bridge100") {
		t.Error("zero value must go by name")
	}
}
