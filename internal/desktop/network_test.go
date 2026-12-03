package desktop

import (
	"context"
	"net/netip"
	"strings"
	"testing"

	"tuidesk/internal/apps/network"
	"tuidesk/internal/netinfo"
	"tuidesk/internal/term"
	"tuidesk/internal/wm"
)

type netHarness struct {
	*fmHarness
	fs      fakeProcFS
	sudo    []string
	sudoOut string
}

func netLine(local, remote, st, uid, inode string) string {
	return "   0: " + local + " " + remote + " " + st + " 00000000:00000000 00:00000000 00000000  " + uid + "        0 " + inode + " 1 0000000000000000 100 0 0 10 0\n"
}

// newNet is a server where root's sshd listens on every address, a resolver
// listens on this computer only, and kim (uid 1000) runs a program with a
// Korean name on port 8080. Someone is logged in over ssh.
func newNet(t *testing.T) *netHarness {
	f := newFM(t)
	head := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	zero6 := strings.Repeat("0", 32)
	h := &netHarness{fmHarness: f, fs: fakeProcFS{
		"/proc/net/tcp": head +
			netLine("3600007F:0035", "00000000:0000", "0A", "33", "148957") +
			netLine("00000000:0016", "00000000:0000", "0A", "0", "66560") +
			netLine("0F05A8C0:1F90", "00000000:0000", "0A", "1000", "70001") +
			netLine("0F05A8C0:0016", "0205A8C0:E1BE", "01", "0", "217506"),
		"/proc/net/tcp6": head + netLine(zero6+":0016", zero6+":0000", "0A", "0", "66562"),
		"/proc/net/udp":  head + netLine("3500007F:0035", "00000000:0000", "07", "33", "148954"),
		"/proc/net/route": "Iface\tDestination\tGateway\tFlags\n" +
			"eth0\t00000000\t0205A8C0\t0003\t0\t0\t100\t00000000\t0\t0\t0\n",
		"/etc/resolv.conf": "nameserver 192.168.5.3\n",

		"/proc/960/comm": "한글서버\n",
		"/proc/960/fd/3": "->socket:[70001]",
		"/proc/812/comm": "sshd\n",

		"/sys/class/net/lo/flags":                 "0x9\n",
		"/sys/class/net/lo/operstate":             "unknown\n",
		"/sys/class/net/lo/ifindex":               "1\n",
		"/sys/class/net/eth0/flags":               "0x1003\n",
		"/sys/class/net/eth0/operstate":           "up\n",
		"/sys/class/net/eth0/address":             "52:55:55:12:34:56\n",
		"/sys/class/net/eth0/ifindex":             "2\n",
		"/sys/class/net/eth0/speed":               "1000\n",
		"/sys/class/net/eth0/statistics/rx_bytes": "5368709120\n",
		"/sys/class/net/eth1/flags":               "0x1003\n",
		"/sys/class/net/eth1/operstate":           "down\n",
		"/sys/class/net/eth1/ifindex":             "3\n",
	}}
	h.sudoOut = "/proc/812/fd/3 socket:[66560]\n/proc/812/fd/4 socket:[66562]\n/proc/812/fd/5 socket:[217506]\n"
	src := netinfo.Source{
		Source: h.fs.source(), Sys: "/sys/class/net", Resolv: []string{"/etc/resolv.conf"},
		Addrs: func() ([]netinfo.IfAddr, error) {
			return []netinfo.IfAddr{{Index: 1, Prefix: netip.MustParsePrefix("127.0.0.1/8")}, {Index: 2, Prefix: netip.MustParsePrefix("192.168.5.15/24")}}, nil
		},
	}
	f.d.NewNetwork = func() wm.App {
		return network.New(f.d, network.Deps{Source: src, User: "kim",
			Sudo: func(_ context.Context, name string, args []string, _ []byte) ([]byte, error) {
				if cmd := name + " " + strings.Join(args, " "); strings.Contains(cmd, "find ") {
					h.sudo = append(h.sudo, cmd) // the rest is the NOPASSWD probe
					return []byte(h.sudoOut), nil
				}
				return nil, nil
			},
		})
	}
	return h
}

func (h *netHarness) app() (*network.App, *wm.Window) {
	h.t.Helper()
	for _, w := range h.d.M.Windows() {
		if a, ok := w.App.(*network.App); ok {
			w.Rect = wm.Rect{X: 0, Y: 1, W: 100, H: 20}
			return a, w
		}
	}
	h.t.Fatal("no Network window")
	return nil, nil
}

func (h *netHarness) open() (*network.App, *wm.Window) {
	h.t.Helper()
	h.key("F9", 0)
	h.rune('w', 0)
	return h.app()
}

func (h *netHarness) must(what string, wants ...string) {
	h.t.Helper()
	for _, want := range wants {
		if !h.screenHas(want) {
			h.t.Fatalf("%s: screen does not show %q", what, want)
		}
	}
}

// Keyboard only: see what is open to the network, filter, walk the three
// lists, read the properties.
func TestNetworkKeyboard(t *testing.T) {
	h := newNet(t)
	a, _ := h.open()
	if len(a.Rows()) != 5 {
		t.Fatalf("5 listening sockets, got %d", len(a.Rows()))
	}
	h.must("ports", "Open ports 5", "Connections 1", "Interfaces 3", "5 of 5 ports · 3 open to the network",
		"this computer only", "the network", "network on eth0", "? (usually ssh)", "한글서버 (960)", "kim", "www-data")

	for _, r := range "8080" {
		h.rune(r, 0)
	}
	if len(a.Rows()) != 1 || !h.screenHas("filter: 8080") {
		t.Fatalf("typing filters: %d rows", len(a.Rows()))
	}
	h.key("Esc", 0)
	h.rune('o', term.ModCtrl)
	if len(a.Rows()) != 3 || !h.screenHas("showing only those") {
		t.Fatalf("Ctrl+O keeps the 3 ports open to the network, got %d", len(a.Rows()))
	}
	for _, r := range a.Rows() {
		if !r.Outside {
			t.Fatalf("a local-only port is listed: %v", r.Cells)
		}
	}
	h.rune('o', term.ModCtrl)

	// Properties of the first port (22 on every address).
	h.key("Home", 0)
	h.key("Enter", 0)
	h.must("port properties", "Properties - port 22", "22 (TCP), usually ssh", "every address of this computer", "1 now",
		"A firewall may still block this port", "not visible: it belongs to root")
	h.key("Enter", 0)

	h.key("Right", 0)
	if a.CurrentView() != network.Conns {
		t.Fatal("Right goes to the connections")
	}
	h.must("connections", "192.168.5.15:22", "192.168.5.2:57790", "Connected", " in ", "1 of 1 connections")
	h.key("Right", 0)
	h.must("interfaces", "eth0", "192.168.5.15/24", "52:55:55:12:34:56", "5.0G", "No link", "Gateway 192.168.5.2 (eth0) · DNS 192.168.5.3")
	h.key("Down", 0)
	h.key("Enter", 0)
	h.must("interface properties", "Properties - eth0", "1000 Mbit/s", "Gateway:")
	h.key("Enter", 0)
	h.key("Right", 0)
	if a.CurrentView() != network.Ports {
		t.Fatal("the lists wrap around")
	}
	h.key("Left", 0)
	if a.CurrentView() != network.Ifaces {
		t.Fatal("Left goes back")
	}
}

// Ctrl+R asks sudo once and names the programs of other users.
func TestNetworkNamesProgramsWithSudo(t *testing.T) {
	h := newNet(t)
	a, _ := h.open()
	h.rune('r', term.ModCtrl)
	h.settle()
	if len(h.sudo) != 1 || !strings.Contains(h.sudo[0], "-lname 'socket:*'") {
		t.Fatalf("sudo ran %v", h.sudo)
	}
	h.must("after sudo", "sshd (812)", "Programs are named")
	if h.screenHas("? (usually ssh)") {
		t.Fatal("sshd is still unnamed")
	}
	h.key("Right", 0)
	h.must("connections after sudo", "sshd (812)")

	// The ssh session ends: its owner is forgotten with it.
	h.fs["/proc/net/tcp"] = strings.Join(strings.Split(h.fs["/proc/net/tcp"], "\n")[:4], "\n") + "\n"
	h.key("F5", 0)
	if len(a.Rows()) != 0 || !h.screenHas("Nothing is connected right now.") {
		t.Fatalf("the connection is gone: %d rows", len(a.Rows()))
	}

	// sudo that returns nothing useful is an error, not an empty success.
	h.sudoOut = "kim is not in the sudoers file.\n"
	h.rune('r', term.ModCtrl)
	h.settle()
	h.must("sudo refused", "Cannot read the programs of other users")
}

// Mouse only: open from the taskbar menu, click a tab, double-click a row,
// copy an address from the right-click menu.
func TestNetworkMouse(t *testing.T) {
	h := newNet(t)
	h.draw()
	h.click(2, h.d.H-1)
	h.clickMenuItem("Network")
	a, w := h.app()
	c := h.draw()
	in := w.Inner()

	find := func(text string) (x, y int) {
		h.t.Helper()
		c = h.draw()
		for row := 0; row < c.H; row++ {
			if i := strings.Index(c.Row(row), text); i >= 0 {
				return term.Width(c.Row(row)[:i]), row
			}
		}
		h.t.Fatalf("%q is not on screen", text)
		return 0, 0
	}
	x, y := find("Connections 1")
	h.click(x+2, y)
	if a.CurrentView() != network.Conns {
		t.Fatal("clicking a tab changes the list")
	}
	h.wait()
	_, y = find("192.168.5.2:57790")
	h.rclick(in.X+30, y)
	if !h.d.MenuOpen() {
		t.Fatal("right click opens the menu")
	}
	h.clickMenuItem("Copy address")
	if got := h.d.ClipboardText(); got != "192.168.5.2:57790" {
		t.Fatalf("copied %q", got)
	}
	h.wait()
	h.click(in.X+30, y)
	h.click(in.X+30, y)
	h.must("double click", "Properties - connection", "Other side:")
	h.key("Enter", 0)

	h.wait()
	x, y = find("Interfaces 3")
	h.click(x+2, y)
	h.wait()
	_, y = find("52:55:55:12:34:56")
	h.rclick(in.X+5, y)
	h.clickMenuItem("Copy address")
	if got := h.d.ClipboardText(); got != "192.168.5.15" {
		t.Fatalf("copied %q", got)
	}
}

// The Linux console has no Hangul glyphs: names are escaped there.
func TestNetworkConsole(t *testing.T) {
	h := newNet(t)
	h.d.SetConsole(true)
	h.open()
	if h.screenHas("한글서버") {
		t.Fatal("Hangul must be escaped on the console")
	}
	// The escaped name is long; the port of that program is still there.
	h.must("console", "8080", "network on eth0")
}

// It is a desktop icon too, and opening it twice raises the same window.
func TestNetworkSingleWindow(t *testing.T) {
	h := newNet(t)
	h.open()
	h.key("F9", 0)
	h.rune('w', 0)
	n := 0
	for _, w := range h.d.M.Windows() {
		if _, ok := w.App.(*network.App); ok {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d Network windows", n)
	}
}
