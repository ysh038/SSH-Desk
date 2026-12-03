// Package network is the Network window (SPEC 7.10, ADR 0008): which ports
// of this server are open and to whom, who is connected right now, and the
// interfaces with their addresses. It only looks; nothing is changed.
package network

import (
	"context"
	"fmt"
	"os/user"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"tuidesk/internal/host"
	"tuidesk/internal/netinfo"
	"tuidesk/internal/sudo"
	"tuidesk/internal/term"
	"tuidesk/internal/ui"
	"tuidesk/internal/wm"
)

// Deps is everything the window needs from the machine; tests replace it.
type Deps struct {
	Source netinfo.Source
	Sudo   sudo.Runner
	User   string
	// Auto starts the background sampler. Tests leave it off and call
	// Sample themselves.
	Auto bool
}

// SystemDeps reads the real machine as the current user.
func SystemDeps() Deps {
	d := Deps{Source: netinfo.System(), Sudo: sudo.Exec, User: "user", Auto: true}
	if u, err := user.Current(); err == nil {
		d.User = u.Username
	}
	return d
}

// seconds between samples.
const pace = 2

const (
	tabsY = 1
	infoY = 2
	headY = 3
	listY = 4
)

// View is one of the three lists.
type View int

const (
	Ports View = iota
	Conns
	Ifaces
	views
)

var viewNames = [views]string{"Open ports", "Connections", "Interfaces"}

type column struct {
	title string
	w     int // 0: the rest of the line
}

var columns = [views][]column{
	Ports:  {{"  Port", 6}, {"Type", 4}, {"Listens on", 22}, {"Open to", 18}, {"User", 16}, {"Program", 0}},
	Conns:  {{"Type", 4}, {"Way", 3}, {"This side", 24}, {"Other side", 24}, {"State", 10}, {"User", 16}, {"Program", 0}},
	Ifaces: {{"Name", 14}, {"State", 7}, {"Address", 26}, {"Hardware address", 17}, {" Received", 9}, {"     Sent", 9}, {"", 0}},
}

// Row is one line of the current list.
type Row struct {
	Key   string
	Cells []string
	Sock  *netinfo.Socket
	Iface *netinfo.Iface
	// Outside marks a port other computers can reach.
	Outside bool
}

// App is the Network window.
type App struct {
	h   host.Host
	dep Deps

	snap    netinfo.Snapshot
	loaded  bool
	err     error
	view    View
	rows    []Row
	sel     [views]string // key of the selected row, per view
	offset  [views]int
	bodyH   int
	outside bool // only ports open to the network
	outN    int  // how many ports are open to the network
	filter  *ui.Input
	tabX    [views + 1]int

	// extra names the programs of other users: socket inode → PID, read
	// once with sudo and dropped as those sockets close.
	extra  atomic.Pointer[map[uint64]int]
	paused atomic.Bool
	kick   chan struct{}
	done   chan struct{}
	closed bool

	cmds   ui.Commands
	chrome *host.Chrome
}

// New opens the window and, with Deps.Auto, starts sampling.
func New(h host.Host, dep Deps) *App {
	a := &App{h: h, dep: dep, filter: ui.NewInput(""), kick: make(chan struct{}, 1), done: make(chan struct{})}
	a.buildCommands()
	a.chrome = host.NewChrome(h, a, &a.cmds)
	if dep.Auto {
		go a.loop()
	} else {
		a.Sample()
	}
	return a
}

func (a *App) Title() string       { return "Network" }
func (a *App) MinSize() (int, int) { return 60, 10 }

func (a *App) Close() error {
	if !a.closed {
		a.closed = true
		close(a.done)
	}
	return nil
}

func (a *App) read() (netinfo.Snapshot, error) {
	var extra map[uint64]int
	if p := a.extra.Load(); p != nil {
		extra = *p
	}
	return a.dep.Source.Read(extra)
}

// loop samples in the background and hands each snapshot to the UI
// goroutine. Only this window's timer runs, and only while it is open
// (CLAUDE.md rule 9).
func (a *App) loop() {
	for {
		snap, err := a.read()
		a.h.Post(func() { a.apply(snap, err) })
		var tick <-chan time.Time
		var t *time.Timer
		if !a.paused.Load() {
			t = time.NewTimer(pace * time.Second)
			tick = t.C
		}
		select {
		case <-a.done:
			if t != nil {
				t.Stop()
			}
			return
		case <-a.kick:
			if t != nil {
				t.Stop()
			}
		case <-tick:
		}
	}
}

func (a *App) refreshNow() {
	if !a.dep.Auto {
		a.Sample()
		return
	}
	select {
	case a.kick <- struct{}{}:
	default:
	}
}

// Sample reads the network now, on the calling goroutine (tests).
func (a *App) Sample() {
	snap, err := a.read()
	a.apply(snap, err)
}

func (a *App) apply(snap netinfo.Snapshot, err error) {
	if a.closed {
		return
	}
	a.loaded, a.err = true, err
	if err != nil {
		return
	}
	a.snap = snap
	// Forget sudo-learned owners of sockets that are gone, so a reused
	// inode number is never given an old name.
	if p := a.extra.Load(); p != nil {
		live := map[uint64]int{}
		for _, list := range [][]netinfo.Socket{snap.Ports, snap.Conns} {
			for _, s := range list {
				if pid, ok := (*p)[s.Inode]; ok {
					live[s.Inode] = pid
				}
			}
		}
		if len(live) != len(*p) {
			a.extra.Store(&live)
		}
	}
	a.rebuild()
}

func (a *App) display(s string) string {
	if a.h.Console() {
		return term.EscapeNonASCII(s)
	}
	return s
}

func (a *App) program(s netinfo.Socket) string {
	if s.PID > 0 {
		return a.display(s.Program) + " (" + strconv.Itoa(s.PID) + ")"
	}
	if svc := netinfo.ServiceName(s.Local.Port()); svc != "" && s.Listen {
		return "? (usually " + svc + ")"
	}
	return "?"
}

func openTo(r netinfo.Reach, iface string) string {
	switch {
	case r == netinfo.ReachLocal:
		return "this computer only"
	case r == netinfo.ReachAny:
		return "the network"
	case iface != "":
		return "network on " + iface
	}
	return "the network"
}

// rebuild makes the rows of the current view and keeps the selection on the
// same item (or, when it is gone, on the same line).
func (a *App) rebuild() {
	at := a.index()
	q := a.filter.Value()
	a.rows = a.rows[:0]
	a.outN = 0
	for _, s := range a.snap.Ports {
		if r, _ := netinfo.ReachOf(s.Local.Addr(), a.snap.Ifaces); r != netinfo.ReachLocal {
			a.outN++
		}
	}
	switch a.view {
	case Ports:
		for i := range a.snap.Ports {
			s := &a.snap.Ports[i]
			r, iface := netinfo.ReachOf(s.Local.Addr(), a.snap.Ifaces)
			out := r != netinfo.ReachLocal
			if (a.outside && !out) || !netinfo.Match(*s, q) {
				continue
			}
			a.rows = append(a.rows, Row{Key: s.Key(), Sock: s, Outside: out, Cells: []string{
				fmt.Sprintf("%6d", s.Local.Port()), s.Proto, s.Local.Addr().String(), openTo(r, iface), a.display(s.User), a.program(*s),
			}})
		}
	case Conns:
		listening := map[string]bool{}
		for _, s := range a.snap.Ports {
			listening[s.Proto+strconv.Itoa(int(s.Local.Port()))] = true
		}
		for i := range a.snap.Conns {
			s := &a.snap.Conns[i]
			if !netinfo.Match(*s, q) {
				continue
			}
			way := "out"
			if listening[s.Proto+strconv.Itoa(int(s.Local.Port()))] {
				way = "in"
			}
			a.rows = append(a.rows, Row{Key: s.Key(), Sock: s, Cells: []string{
				s.Proto, way, s.Local.String(), s.Remote.String(), s.StateName(), a.display(s.User), a.program(*s),
			}})
		}
	case Ifaces:
		for i := range a.snap.Ifaces {
			it := &a.snap.Ifaces[i]
			if !netinfo.MatchIface(*it, q) {
				continue
			}
			addr := "-"
			if len(it.Addrs) > 0 {
				addr = it.Addrs[0].String()
				if len(it.Addrs) > 1 {
					addr += " +" + strconv.Itoa(len(it.Addrs)-1)
				}
			}
			mac := it.MAC
			if mac == "" {
				mac = "-"
			}
			a.rows = append(a.rows, Row{Key: it.Name, Iface: it, Cells: []string{
				a.display(it.Name), it.State(), addr, mac, fmt.Sprintf("%9s", ui.HumanSize(int64(it.Rx))), fmt.Sprintf("%9s", ui.HumanSize(int64(it.Tx))), "",
			}})
		}
	}
	if a.index() < 0 && len(a.rows) > 0 {
		a.sel[a.view] = a.rows[min(max(at, 0), len(a.rows)-1)].Key
	}
	a.ensureVisible()
}

// Rows returns the listed rows (tests).
func (a *App) Rows() []Row { return a.rows }

// CurrentView returns the list being shown (tests).
func (a *App) CurrentView() View { return a.view }

func (a *App) index() int {
	for i, r := range a.rows {
		if r.Key == a.sel[a.view] {
			return i
		}
	}
	return -1
}

func (a *App) current() (Row, bool) {
	if i := a.index(); i >= 0 {
		return a.rows[i], true
	}
	return Row{}, false
}

func (a *App) move(delta int) {
	if len(a.rows) == 0 {
		return
	}
	i := min(max(max(a.index(), 0)+delta, 0), len(a.rows)-1)
	a.sel[a.view] = a.rows[i].Key
	a.ensureVisible()
}

func (a *App) ensureVisible() {
	h, i := max(a.bodyH, 1), a.index()
	off := a.offset[a.view]
	if i >= 0 && i < off {
		off = i
	}
	if i >= off+h {
		off = i - h + 1
	}
	a.offset[a.view] = min(max(off, 0), max(len(a.rows)-h, 0))
}

func (a *App) setView(v View) {
	a.view = (v%views + views) % views
	a.filter.Clear()
	a.rebuild()
}

// ---- commands ----

func (a *App) buildCommands() {
	has := func() bool { _, ok := a.current(); return ok }
	c := func(id, menu, title, hint string, keys []string, en func() bool, run func()) *ui.Command {
		return &ui.Command{ID: id, Menu: menu, Title: title, Hint: hint, Keys: keys, Enabled: en, Run: run}
	}
	sep := func(menu string) *ui.Command { return &ui.Command{Menu: menu, Title: "-"} }
	withRow := func(fn func(Row)) func() {
		return func() {
			if r, ok := a.current(); ok {
				fn(r)
			}
		}
	}
	a.cmds.Add(
		c("props", "Network", "Properties...", "Properties", []string{"Enter", "Ctrl+P", "Alt+Enter"}, has, withRow(a.properties)),
		c("copy", "Network", "Copy address", "", nil, has, withRow(a.copyAddress)),
		c("copyport", "Network", "Copy port number", "", nil, func() bool { r, ok := a.current(); return ok && r.Sock != nil }, withRow(func(r Row) {
			port := strconv.Itoa(int(r.Sock.Local.Port()))
			a.h.SetClipboardText(port)
			a.h.Notify("Copied "+port, false)
		})),
		sep("Network"),
		c("owners", "Network", "Name the programs of other users (sudo)...", "Name programs", []string{"Ctrl+R"}, nil, a.askOwners),

		c("next", "View", "Next list", "Next list", []string{"Right"}, nil, func() { a.setView(a.view + 1) }),
		c("prev", "View", "Previous list", "", []string{"Left"}, nil, func() { a.setView(a.view - 1) }),
		sep("View"),
		c("ports", "View", "Open ports", "", nil, nil, func() { a.setView(Ports) }),
		c("conns", "View", "Connections", "", nil, nil, func() { a.setView(Conns) }),
		c("ifaces", "View", "Interfaces", "", nil, nil, func() { a.setView(Ifaces) }),
		sep("View"),
		c("outside", "View", "Only ports open to the network", "Network only", []string{"Ctrl+O"}, nil, func() {
			a.outside = !a.outside
			if a.view != Ports {
				a.view = Ports
				a.filter.Clear()
			}
			a.rebuild()
		}),
		sep("View"),
		c("refresh", "View", "Refresh now", "Refresh", []string{"F5"}, nil, a.refreshNow),
		c("pause", "View", "Pause or resume updates", "", nil, nil, func() {
			a.paused.Store(!a.paused.Load())
			a.refreshNow() // wakes the sampler so it picks the change up
			if a.paused.Load() {
				a.h.Notify("Network is paused: "+term.KeyLabel("F5")+" refreshes", false)
			}
		}),
		sep("View"),
		c("palette", "View", "Command search...", "Commands", []string{"Ctrl+K"}, nil, func() { a.h.ShowPalette(&a.cmds) }),
	)
	a.cmds.ByID("palette").HintPinned = true
}

func (a *App) copyAddress(r Row) {
	text := ""
	switch {
	case r.Iface != nil:
		if len(r.Iface.Addrs) == 0 {
			a.h.Notify(a.display(r.Iface.Name)+" has no address", true)
			return
		}
		text = r.Iface.Addrs[0].Addr().String()
	case r.Sock.Listen:
		text = r.Sock.Local.String()
	default:
		text = r.Sock.Remote.String()
	}
	a.h.SetClipboardText(text)
	a.h.Notify("Copied "+text, false)
}

// askOwners reads, once and with sudo, which process holds every socket.
// Without it only this user's own programs can be named.
func (a *App) askOwners() {
	root := a.dep.Source.Root
	host.RunSudo(a.h, a.dep.Sudo, a.dep.User, "Reading the programs behind the ports", [][]string{netinfo.OwnersCommand(root)}, func(out []byte, err error) {
		if err == context.Canceled {
			a.h.Notify("Cancelled", true)
			return
		}
		m := netinfo.ParseOwners(string(out), root)
		if len(m) == 0 {
			msg := sudo.Explain(out, a.dep.User)
			if msg == "" {
				msg = strings.TrimSpace(string(out))
			}
			if msg == "" && err != nil {
				msg = err.Error()
			}
			if msg == "" {
				msg = "sudo returned nothing."
			}
			a.h.ShowError("Cannot read the programs of other users", msg, strings.TrimSpace(string(out)))
			return
		}
		a.extra.Store(&m)
		a.refreshNow()
		a.h.Notify("Programs are named. For ports opened later, press "+term.KeyLabel("Ctrl+R")+" again", false)
	})
}

func (a *App) properties(r Row) {
	var b strings.Builder
	line := func(k, v string) {
		if v != "" {
			fmt.Fprintf(&b, "%-11s %s\n", k+":", v)
		}
	}
	title := ""
	switch {
	case r.Iface != nil:
		it := r.Iface
		title = a.display(it.Name)
		line("Name", a.display(it.Name))
		line("State", map[string]string{"Up": "Up", "Off": "Off (switched off)", "No link": "No link (cable unplugged or no signal)"}[it.State()])
		for i, p := range it.Addrs {
			k := ""
			if i == 0 {
				k = "Address:"
			}
			fmt.Fprintf(&b, "%-11s %s\n", k, p.String())
		}
		line("Hardware", it.MAC)
		if it.Speed > 0 {
			line("Speed", strconv.Itoa(it.Speed)+" Mbit/s")
		}
		if it.MTU > 0 {
			line("MTU", strconv.Itoa(it.MTU))
		}
		line("Received", ui.HumanSize(int64(it.Rx)))
		line("Sent", ui.HumanSize(int64(it.Tx)))
		for _, g := range a.snap.Gateways {
			if g.Iface == it.Name {
				line("Gateway", g.Addr.String())
			}
		}
	case r.Sock.Listen:
		s := r.Sock
		title = "port " + strconv.Itoa(int(s.Local.Port()))
		port := strconv.Itoa(int(s.Local.Port())) + " (" + s.Proto + ")"
		if svc := netinfo.ServiceName(s.Local.Port()); svc != "" {
			port += ", usually " + svc
		}
		line("Port", port)
		line("Listens on", s.Local.Addr().String())
		reach, iface := netinfo.ReachOf(s.Local.Addr(), a.snap.Ifaces)
		switch reach {
		case netinfo.ReachLocal:
			line("Open to", "this computer only: other computers cannot connect")
		case netinfo.ReachAny:
			line("Open to", "the network: every address of this computer")
		default:
			if iface != "" {
				line("Open to", "the network, through "+a.display(iface)+" only")
			} else {
				line("Open to", "the network, on this address only")
			}
		}
		line("User", a.display(s.User))
		a.programLine(line, *s)
		n := 0
		for _, c := range a.snap.Conns {
			if c.Proto == s.Proto && c.Local.Port() == s.Local.Port() {
				n++
			}
		}
		line("Connected", strconv.Itoa(n)+" now")
		if reach != netinfo.ReachLocal {
			b.WriteString("\nA firewall may still block this port: firewall rules are not read here.\n")
		}
	default:
		s := r.Sock
		title = "connection"
		line("Type", s.Proto)
		line("This side", s.Local.String())
		line("Other side", s.Remote.String())
		line("State", s.StateName())
		line("User", a.display(s.User))
		a.programLine(line, *s)
	}
	a.h.Confirm("Properties - "+title, strings.TrimRight(b.String(), "\n"), []string{"Close"}, func(int) {})
}

func (a *App) programLine(line func(k, v string), s netinfo.Socket) {
	if s.PID > 0 {
		line("Program", a.display(s.Program)+" (PID "+strconv.Itoa(s.PID)+")")
		return
	}
	line("Program", "not visible: it belongs to "+a.display(s.User)+". "+term.KeyLabel("Ctrl+R")+" asks sudo for it")
}

// ---- events ----

func (a *App) HandleEvent(ev term.Event) bool {
	switch ev := ev.(type) {
	case term.KeyEvent:
		return a.handleKey(ev.Key)
	case term.MouseEvent:
		return a.handleMouse(ev.Gesture)
	case term.PasteEvent:
		a.filter.Paste(ev.Text)
		a.rebuild()
		return true
	}
	return false
}

func (a *App) handleKey(k term.Key) bool {
	page := max(a.bodyH-1, 1)
	switch k.String() {
	case "Up":
		a.move(-1)
	case "Down":
		a.move(1)
	case "PgUp":
		a.move(-page)
	case "PgDn":
		a.move(page)
	case "Home", "Ctrl+Home", "Alt+Up":
		a.move(-len(a.rows))
	case "End", "Ctrl+End", "Alt+Down":
		a.move(len(a.rows))
	case "Shift+F10":
		a.contextMenu(8, listY+max(a.index(), 0)-a.offset[a.view]+1)
	case "Esc":
		if a.filter.Value() == "" {
			return false
		}
		a.filter.Clear()
		a.rebuild()
	case "Backspace":
		if a.filter.Value() == "" {
			return false
		}
		a.filter.HandleKey(k)
		a.rebuild()
	default:
		if a.chrome.HandleKey(k) {
			return true
		}
		// Typing filters the list, like in a file window.
		if k.IsRune() && k.Mod&(term.ModCtrl|term.ModAlt|term.ModMeta) == 0 && k.Rune >= ' ' {
			a.filter.HandleKey(term.Key{Name: "End"})
			a.filter.HandleKey(k)
			a.rebuild()
			return true
		}
		return false
	}
	return true
}

func (a *App) contextMenu(x, y int) {
	a.h.OpenMenu(a, x, y, a.cmds.MenuItems("Network"), func(id string) { a.cmds.Run(id) })
}

func (a *App) rowAt(y int) int {
	if y < listY || y >= listY+a.bodyH {
		return -1
	}
	if i := a.offset[a.view] + y - listY; i < len(a.rows) {
		return i
	}
	return -1
}

func (a *App) handleMouse(g term.Gesture) bool {
	switch g.Kind {
	case term.GestureWheel:
		n := ui.WheelLines
		if g.Wheel == term.WheelUp {
			n = -n
		}
		a.offset[a.view] = min(max(a.offset[a.view]+n, 0), max(len(a.rows)-max(a.bodyH, 1), 0))
		return true
	case term.GesturePress:
		if i := a.rowAt(g.Y); i >= 0 {
			a.sel[a.view] = a.rows[i].Key
		}
		return true
	case term.GestureClick:
		switch {
		case g.Y == 0:
			return g.Button == term.ButtonLeft && a.chrome.ClickBar(g.X)
		case g.Y == tabsY && g.Button == term.ButtonLeft:
			for v := View(0); v < views; v++ {
				if g.X >= a.tabX[v] && g.X < a.tabX[v+1] {
					a.setView(v)
				}
			}
			return true
		}
		i := a.rowAt(g.Y)
		if i < 0 {
			return true
		}
		a.sel[a.view] = a.rows[i].Key
		switch {
		case g.Button == term.ButtonRight:
			a.contextMenu(g.X, g.Y)
		case g.Button == term.ButtonLeft && g.Count == 2:
			a.properties(a.rows[i])
		}
		return true
	}
	return false
}

// ---- drawing ----

func clipTo(s string, w int) string {
	if term.Width(s) <= w {
		return s
	}
	var out []rune
	cw := 0
	for _, r := range s {
		rw := term.RuneWidth(r)
		if cw+rw > w-1 {
			break
		}
		out = append(out, r)
		cw += rw
	}
	return string(out) + "~"
}

func (a *App) info() string {
	var info string
	switch a.view {
	case Ports:
		info = fmt.Sprintf(" %d of %d ports · %d open to the network", len(a.rows), len(a.snap.Ports), a.outN)
		if a.outside {
			info += " · showing only those"
		}
	case Conns:
		info = fmt.Sprintf(" %d of %d connections", len(a.rows), len(a.snap.Conns))
	case Ifaces:
		var gw []string
		for _, g := range a.snap.Gateways {
			gw = append(gw, g.Addr.String()+" ("+a.display(g.Iface)+")")
		}
		info = " Gateway " + strings.Join(gw, ", ")
		if len(gw) == 0 {
			info = " No gateway"
		}
		if len(a.snap.DNS) > 0 {
			info += " · DNS " + strings.Join(a.snap.DNS, ", ")
		}
	}
	if a.paused.Load() {
		info += " · paused"
	}
	if q := a.filter.Value(); q != "" {
		info += " · filter: " + a.display(q) + "  (" + term.KeyLabel("Esc") + " clears)"
	} else if a.view != Ifaces {
		info += " · type to filter"
	}
	return info
}

func (a *App) Draw(s wm.Surface, focused bool) {
	w, h := s.Size()
	a.bodyH = max(h-listY-a.chrome.HintRows(), 0)
	a.offset[a.view] = min(max(a.offset[a.view], 0), max(len(a.rows)-max(a.bodyH, 1), 0))
	s.Clear(wm.StyleBody)
	a.chrome.DrawBar(s)
	a.chrome.DrawHints(s)

	switch {
	case a.err != nil:
		s.Text(1, tabsY, "The Network window works on Linux: it reads /proc/net, which this system does not have.", wm.StyleBodyDim)
		s.Text(1, infoY, "("+a.err.Error()+")", wm.StyleBodyDim)
		return
	case !a.loaded:
		s.Text(1, tabsY, "Reading the network...", wm.StyleBodyDim)
		return
	}

	// The three lists as tabs; the current one is highlighted.
	x := 1
	counts := [views]int{len(a.snap.Ports), len(a.snap.Conns), len(a.snap.Ifaces)}
	for v := View(0); v < views; v++ {
		label := " " + viewNames[v] + " " + strconv.Itoa(counts[v]) + " "
		st := wm.StyleBodyDim
		if v == a.view {
			st = wm.StyleHeader
		}
		a.tabX[v] = x
		tab := wm.Rect{X: x, Y: tabsY, W: term.Width(label), H: 1}
		s.Text(x, tabsY, label, st)
		if v != a.view {
			s.Hot(tab, wm.StyleHover)
		}
		x += tab.W + 1
	}
	a.tabX[views] = x
	s.Text(0, infoY, a.info(), wm.StyleBodyDim)

	cols := columns[a.view]
	head := s.Sub(wm.Rect{X: 0, Y: headY, W: w, H: 1})
	head.Clear(wm.StyleHeader)
	x = 1
	for _, c := range cols {
		head.Text(x, 0, c.title, wm.StyleHeader)
		x += c.w + 1
	}

	textW := w
	if len(a.rows) > a.bodyH && a.bodyH > 0 {
		textW = w - 1
		ui.DrawScrollbar(s.Sub(wm.Rect{X: w - 1, Y: listY, W: 1, H: a.bodyH}), len(a.rows), a.offset[a.view], a.bodyH)
	}
	if len(a.rows) == 0 && a.bodyH > 0 {
		msg := "Nothing matches. Press " + term.KeyLabel("Esc") + " to clear the filter."
		if a.filter.Value() == "" {
			msg = [views]string{"No program is listening on a port.", "Nothing is connected right now.", "No network interface was found."}[a.view]
			if a.view == Ports && a.outside {
				msg = "No port is open to the network. " + term.KeyLabel("Ctrl+O") + " shows all ports."
			}
		}
		s.Text(2, listY, msg, wm.StyleBodyDim)
	}
	off := a.offset[a.view]
	for y := 0; y < a.bodyH && off+y < len(a.rows); y++ {
		r := a.rows[off+y]
		st := wm.StyleBody
		if r.Key == a.sel[a.view] {
			st = wm.StyleMenu
			if focused {
				st = wm.StyleSelected
			}
		}
		row := s.Sub(wm.Rect{X: 0, Y: listY + y, W: textW, H: 1})
		if st == wm.StyleBody && row.Hovered() {
			st = wm.StyleHover
		}
		row.Clear(st)
		x := 1
		for i, c := range cols {
			cell := r.Cells[i]
			if c.w > 0 {
				cell = term.PadRight(clipTo(cell, c.w), c.w)
			}
			row.Text(x, 0, cell, st)
			x += c.w + 1
		}
	}
}
