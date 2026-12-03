package netinfo

import (
	"errors"
	"net/netip"
	"sort"
	"strings"
	"testing"

	"tuidesk/internal/procs"
)

// FakeFS is a /proc and /sys held in a map: path → contents, or "->target"
// for a link. Nothing real is read.
type fakeFS map[string]string

func (f fakeFS) source() Source {
	return Source{
		Source: procs.Source{
			Root: "/proc",
			ReadFile: func(p string) ([]byte, error) {
				v, ok := f[p]
				if !ok || strings.HasPrefix(v, "->") {
					return nil, errors.New("no such file")
				}
				return []byte(v), nil
			},
			ReadDir: func(p string) ([]string, error) {
				if f[p] == "!denied" {
					return nil, errors.New("permission denied")
				}
				seen := map[string]bool{}
				for k := range f {
					if rest, ok := strings.CutPrefix(k, p+"/"); ok {
						name, _, _ := strings.Cut(rest, "/")
						seen[name] = true
					}
				}
				var out []string
				for n := range seen {
					out = append(out, n)
				}
				sort.Strings(out)
				if len(out) == 0 {
					return nil, errors.New("no such folder")
				}
				return out, nil
			},
			Readlink: func(p string) (string, error) {
				if v, ok := f[p]; ok && strings.HasPrefix(v, "->") {
					return v[2:], nil
				}
				return "", errors.New("not a link")
			},
			UserName: func(uid int) string { return map[int]string{0: "root", 1000: "kim"}[uid] },
		},
		Sys:    "/sys/class/net",
		Resolv: []string{"/run/systemd/resolve/resolv.conf", "/etc/resolv.conf"},
		Addrs: func() ([]IfAddr, error) {
			return []IfAddr{
				{1, netip.MustParsePrefix("127.0.0.1/8")},
				{2, netip.MustParsePrefix("192.168.5.15/24")},
				{2, netip.MustParsePrefix("fe80::5055:55ff:fe12:3456/64")},
			}, nil
		},
	}
}

const head = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"

func line(local, remote, st string, uid int, inode string) string {
	return "   0: " + local + " " + remote + " " + st + " 00000000:00000000 00:00000000 00000000  " +
		map[int]string{0: "0", 991: "991", 1000: "1000"}[uid] + "        0 " + inode + " 1 0000000000000000 100 0 0 10 0\n"
}

func server() fakeFS {
	zero6 := strings.Repeat("0", 32)
	return fakeFS{
		"/proc/net/tcp": head +
			line("3600007F:0035", "00000000:0000", "0A", 991, "148957") + // resolved, this computer only
			line("00000000:0016", "00000000:0000", "0A", 0, "66560") + // sshd, any network
			line("0F05A8C0:1F90", "00000000:0000", "0A", 1000, "70001") + // kim's server on eth0 only
			line("0F05A8C0:0016", "0205A8C0:E1BE", "01", 0, "217506"), // an ssh session
		"/proc/net/tcp6": head +
			line(zero6+":0016", zero6+":0000", "0A", 0, "66562") +
			line("0000000000000000FFFF00000F05A8C0:1F90", "0000000000000000FFFF00000900000A:C000", "01", 1000, "70002"),
		"/proc/net/udp": head +
			line("3500007F:0035", "00000000:0000", "07", 991, "148954") +
			line("0F05A8C0:0044", "0205A8C0:0043", "01", 0, "5001"),
		"/proc/net/route": "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
			"eth0\t00000000\t0205A8C0\t0003\t0\t0\t100\t00000000\t0\t0\t0\n" +
			"eth0\t0005A8C0\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n",
		"/proc/net/ipv6_route": zero6 + " 00 " + zero6 + " 00 fe800000000000000000000000000001 00000400 00000001 00000000 00000003 eth0\n" +
			"fe800000000000000000000000000000 40 " + zero6 + " 00 " + zero6 + " 00000100 00000001 00000000 00000001 eth0\n",
		"/run/systemd/resolve/resolv.conf": "# comment\nnameserver 192.168.5.3\nnameserver 10.0.0.53\nsearch lan\n",
		"/etc/resolv.conf":                 "nameserver 127.0.0.53\n",

		// kim's own program: its sockets can be seen.
		"/proc/960/comm": "한글서버\n",
		"/proc/960/fd/0": "->/dev/pts/0",
		"/proc/960/fd/3": "->socket:[70001]",
		"/proc/960/fd/4": "->socket:[70002]",
		// root's sshd: the fd folder cannot be opened.
		"/proc/812/comm": "sshd\n",
		"/proc/812/fd":   "!denied",

		"/sys/class/net/lo/flags":                 "0x9\n",
		"/sys/class/net/lo/operstate":             "unknown\n",
		"/sys/class/net/lo/address":               "00:00:00:00:00:00\n",
		"/sys/class/net/lo/ifindex":               "1\n",
		"/sys/class/net/lo/mtu":                   "65536\n",
		"/sys/class/net/lo/statistics/rx_bytes":   "1000\n",
		"/sys/class/net/lo/statistics/tx_bytes":   "1000\n",
		"/sys/class/net/eth0/flags":               "0x1003\n",
		"/sys/class/net/eth0/operstate":           "up\n",
		"/sys/class/net/eth0/address":             "52:55:55:12:34:56\n",
		"/sys/class/net/eth0/ifindex":             "2\n",
		"/sys/class/net/eth0/mtu":                 "1500\n",
		"/sys/class/net/eth0/speed":               "1000\n",
		"/sys/class/net/eth0/statistics/rx_bytes": "5368709120\n",
		"/sys/class/net/eth0/statistics/tx_bytes": "1048576\n",
		"/sys/class/net/eth1/flags":               "0x1003\n",
		"/sys/class/net/eth1/operstate":           "down\n",
		"/sys/class/net/eth1/address":             "52:55:55:12:34:57\n",
		"/sys/class/net/eth1/ifindex":             "3\n",
		"/sys/class/net/eth1/speed":               "-1\n",
		"/sys/class/net/bonding_masters":          "\n",
	}
}

func TestParseSockets(t *testing.T) {
	got := ParseSockets(server()["/proc/net/tcp"], "TCP")
	if len(got) != 4 {
		t.Fatalf("4 sockets, got %d", len(got))
	}
	for i, want := range []string{"127.0.0.54:53", "0.0.0.0:22", "192.168.5.15:8080", "192.168.5.15:22"} {
		if got[i].Local.String() != want {
			t.Errorf("socket %d: local %s, want %s", i, got[i].Local, want)
		}
	}
	if !got[0].Listen || !got[1].Listen || got[3].Listen {
		t.Error("state 0A listens, 01 is a connection")
	}
	if got[3].Remote.String() != "192.168.5.2:57790" || got[3].StateName() != "Connected" {
		t.Errorf("connection: %s %s", got[3].Remote, got[3].StateName())
	}
	if got[0].UID != 991 || got[1].Inode != 66560 {
		t.Errorf("uid %d inode %d", got[0].UID, got[1].Inode)
	}

	six := ParseSockets(server()["/proc/net/tcp6"], "TCP")
	if six[0].Local.String() != "[::]:22" {
		t.Errorf("IPv6 any: %s", six[0].Local)
	}
	// An IPv4 peer on an IPv6 socket is shown as IPv4.
	if six[1].Local.String() != "192.168.5.15:8080" || six[1].Remote.String() != "10.0.0.9:49152" {
		t.Errorf("mapped: %s %s", six[1].Local, six[1].Remote)
	}
	if lo, ok := parseAddrPort("00000000000000000000000001000000:0035"); !ok || lo.String() != "[::1]:53" {
		t.Errorf("::1 parsed as %s", lo)
	}
	for _, bad := range []string{"", "xyz", "0100007F", "0100007F:zz", "01007F:0035"} {
		if _, ok := parseAddrPort(bad); ok {
			t.Errorf("%q must not parse", bad)
		}
	}
}

func TestRead(t *testing.T) {
	snap, err := server().source().Read(nil)
	if err != nil {
		t.Fatal(err)
	}
	var ports []string
	for _, s := range snap.Ports {
		ports = append(ports, s.Proto+" "+s.Local.String()+" "+s.User+" "+s.Program)
	}
	want := []string{
		"TCP 0.0.0.0:22 root ", "TCP [::]:22 root ", "TCP 127.0.0.54:53 991 ", "UDP 127.0.0.53:53 991 ",
		"TCP 192.168.5.15:8080 kim 한글서버",
	}
	if strings.Join(ports, "|") != strings.Join(want, "|") {
		t.Fatalf("ports:\n got %q\nwant %q", ports, want)
	}
	if len(snap.Conns) != 3 {
		t.Fatalf("3 connections (ssh, dhcp over UDP, kim's client), got %d", len(snap.Conns))
	}
	if c := snap.Conns[2]; c.Program != "한글서버" || c.PID != 960 || c.Remote.String() != "10.0.0.9:49152" {
		t.Errorf("kim's connection: %+v", c)
	}

	if len(snap.Ifaces) != 3 || snap.Ifaces[0].Name != "lo" || snap.Ifaces[1].Name != "eth0" {
		t.Fatalf("interfaces in index order, bonding_masters skipped: %+v", snap.Ifaces)
	}
	lo, eth0, eth1 := snap.Ifaces[0], snap.Ifaces[1], snap.Ifaces[2]
	if !lo.Loopback || lo.State() != "Up" || lo.MAC != "" {
		t.Errorf("lo: %+v", lo)
	}
	if eth0.State() != "Up" || eth0.Speed != 1000 || eth0.Rx != 5368709120 || len(eth0.Addrs) != 2 || eth0.Addrs[0].String() != "192.168.5.15/24" {
		t.Errorf("eth0: %+v", eth0)
	}
	if eth1.State() != "No link" || eth1.Speed != 0 || len(eth1.Addrs) != 0 {
		t.Errorf("eth1 has no cable: %+v", eth1)
	}

	if len(snap.Gateways) != 2 || snap.Gateways[0].Addr.String() != "192.168.5.2" || snap.Gateways[0].Iface != "eth0" || snap.Gateways[1].Addr.String() != "fe80::1" {
		t.Errorf("gateways: %+v", snap.Gateways)
	}
	if strings.Join(snap.DNS, ",") != "192.168.5.3,10.0.0.53" {
		t.Errorf("DNS comes from the systemd-resolved file first: %v", snap.DNS)
	}
}

func TestReadWithSudoOwners(t *testing.T) {
	fs := server()
	out := "/proc/812/fd/3 socket:[66560]\n/proc/812/fd/4 socket:[66562]\n/proc/900/fd/4 socket:[217506]\n/proc/812/fd/9 socket:[217506]\n" +
		"/proc/1/fd/40 socket:[5001]\n/proc/1/fd/41 socket:[66560]\nnoise\n/proc/x/fd/1 socket:[1]\n/proc/5/fd/1 pipe:[9]\n"
	extra := ParseOwners(out, "/proc")
	if len(extra) != 4 || extra[66560] != 812 || extra[217506] != 812 {
		t.Fatalf("inode → lowest PID, but systemd (PID 1) loses to the server: %v", extra)
	}
	snap, _ := fs.source().Read(extra)
	if snap.Ports[0].Program != "sshd" || snap.Ports[0].PID != 812 {
		t.Errorf("sshd is named after sudo: %+v", snap.Ports[0])
	}
	// PID 1 has no comm in the fixture (it ended meanwhile): stays unknown.
	for _, c := range snap.Conns {
		if c.Inode == 5001 && c.PID != 0 {
			t.Errorf("a process that is gone must stay unknown: %+v", c)
		}
	}
	if cmd := OwnersCommand("/proc"); cmd[0] != "sh" || !strings.Contains(cmd[2], "-lname 'socket:*'") {
		t.Errorf("command: %v", cmd)
	}
}

func TestReadWithoutProc(t *testing.T) {
	if _, err := (fakeFS{}).source().Read(nil); err == nil {
		t.Fatal("no /proc/net: an error, not an empty list")
	}
	// IPv6 switched off: tcp6 and udp6 are missing, the rest still works.
	fs := server()
	delete(fs, "/proc/net/tcp6")
	delete(fs, "/proc/net/ipv6_route")
	snap, err := fs.source().Read(nil)
	if err != nil || len(snap.Ports) != 4 || len(snap.Gateways) != 1 {
		t.Fatalf("IPv4 only: %v %d ports %d gateways", err, len(snap.Ports), len(snap.Gateways))
	}
	// No systemd-resolved: /etc/resolv.conf is used.
	delete(fs, "/run/systemd/resolve/resolv.conf")
	if snap, _ = fs.source().Read(nil); strings.Join(snap.DNS, ",") != "127.0.0.53" {
		t.Errorf("DNS: %v", snap.DNS)
	}
}

func TestReachOf(t *testing.T) {
	snap, _ := server().source().Read(nil)
	for _, c := range []struct {
		addr  string
		want  Reach
		iface string
	}{
		{"127.0.0.54", ReachLocal, ""}, {"::1", ReachLocal, ""}, {"0.0.0.0", ReachAny, ""}, {"::", ReachAny, ""},
		{"192.168.5.15", ReachIface, "eth0"}, {"127.0.0.1", ReachLocal, ""}, {"10.9.9.9", ReachIface, ""},
	} {
		r, iface := ReachOf(netip.MustParseAddr(c.addr), snap.Ifaces)
		if r != c.want || iface != c.iface {
			t.Errorf("%s: got %d %q, want %d %q", c.addr, r, iface, c.want, c.iface)
		}
	}
}

func TestMatch(t *testing.T) {
	snap, _ := server().source().Read(nil)
	count := func(q string) int {
		n := 0
		for _, s := range snap.Ports {
			if Match(s, q) {
				n++
			}
		}
		return n
	}
	for q, want := range map[string]int{"": 5, "22": 2, "ssh": 2, "udp": 1, "한글": 1, "kim 8080": 1, "tcp root": 2, "nothing": 0, "TCP": 4} {
		if got := count(q); got != want {
			t.Errorf("filter %q: %d ports, want %d", q, got, want)
		}
	}
	if !MatchIface(snap.Ifaces[1], "192.168 up") || MatchIface(snap.Ifaces[2], "192.168") || !MatchIface(snap.Ifaces[2], "no link") {
		t.Error("interface filter")
	}
	if ServiceName(22) != "ssh" || ServiceName(8081) != "" {
		t.Error("service names")
	}
}
