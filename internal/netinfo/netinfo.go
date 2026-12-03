// Package netinfo reads the network state of this server (SPEC 7.10, ADR
// 0008): interfaces and their addresses, the ports programs listen on, the
// connections that are open now, the gateway and the DNS servers. It only
// reads /proc, /sys and resolv.conf; it never opens a connection and does
// not import package net (CLAUDE.md rule 3). Everything goes through Source,
// so the parsing is tested with fixtures.
package netinfo

import (
	"errors"
	"net/netip"
	"sort"
	"strconv"
	"strings"

	"tuidesk/internal/procs"
)

// IfAddr is one address of an interface, as the kernel reports it.
type IfAddr struct {
	Index  int // interface index
	Prefix netip.Prefix
}

// Source is where network information comes from.
type Source struct {
	// Source reads /proc (Root, ReadFile, ReadDir, Readlink, UserName).
	procs.Source
	// Sys is the folder with one entry per interface ("/sys/class/net").
	Sys string
	// Resolv lists resolv.conf candidates; the first readable one is used.
	Resolv []string
	// Addrs asks the kernel for every interface address.
	Addrs func() ([]IfAddr, error)
}

// System reads the real machine.
func System() Source {
	return Source{
		Source: procs.System(),
		Sys:    "/sys/class/net",
		// systemd-resolved puts a stub (127.0.0.53) in /etc/resolv.conf and
		// the servers it really asks here.
		Resolv: []string{"/run/systemd/resolve/resolv.conf", "/etc/resolv.conf"},
		Addrs:  systemAddrs,
	}
}

// Iface is one network interface.
type Iface struct {
	Name     string
	Index    int
	Up       bool   // switched on by the administrator
	Link     string // operstate: "up", "down", "unknown"...
	Loopback bool
	MAC      string
	MTU      int
	Speed    int // Mbit/s (0: unknown)
	Rx, Tx   uint64
	Addrs    []netip.Prefix
}

// State is what the State column shows.
func (i Iface) State() string {
	switch {
	case !i.Up:
		return "Off"
	case i.Link == "down" || i.Link == "lowerlayerdown" || i.Link == "notpresent":
		return "No link"
	}
	return "Up"
}

// Socket is one line of /proc/net/{tcp,udp}{,6}.
type Socket struct {
	Proto   string // "TCP" or "UDP"
	Local   netip.AddrPort
	Remote  netip.AddrPort
	St      int // kernel state number
	Listen  bool
	UID     int
	User    string
	Inode   uint64
	PID     int    // 0: unknown (the program belongs to someone else)
	Program string // "" with PID 0
}

// Key identifies the socket across snapshots.
func (s Socket) Key() string {
	return s.Proto + " " + s.Local.String() + " " + s.Remote.String() + " " + strconv.FormatUint(s.Inode, 10)
}

// StateName is the connection state in plain words.
func (s Socket) StateName() string {
	if s.Proto == "UDP" {
		return "Open"
	}
	switch s.St {
	case 1:
		return "Connected"
	case 2, 3:
		return "Connecting"
	case 10:
		return "Listening"
	case 4, 5, 6, 7, 8, 9, 11:
		return "Closing"
	}
	return "?"
}

// Gateway is a default route.
type Gateway struct {
	Addr  netip.Addr
	Iface string
}

// Snapshot is the network state at one moment.
type Snapshot struct {
	Ifaces   []Iface
	Ports    []Socket // listening
	Conns    []Socket // connected to someone
	Gateways []Gateway
	DNS      []string
}

// Read takes a snapshot. extra maps socket inodes to PIDs learned with sudo
// (nil: none); it names the programs this user may not look into.
func (src Source) Read(extra map[uint64]int) (Snapshot, error) {
	var snap Snapshot
	any := false
	for _, f := range []struct{ file, proto string }{{"tcp", "TCP"}, {"tcp6", "TCP"}, {"udp", "UDP"}, {"udp6", "UDP"}} {
		b, err := src.ReadFile(src.Root + "/net/" + f.file)
		if err != nil {
			continue // IPv6 may be switched off
		}
		any = true
		for _, s := range ParseSockets(string(b), f.proto) {
			if s.Listen {
				snap.Ports = append(snap.Ports, s)
			} else {
				snap.Conns = append(snap.Conns, s)
			}
		}
	}
	if !any {
		return snap, errors.New("cannot read " + src.Root + "/net/tcp")
	}
	owners := src.owners()
	comm := map[int]string{}
	fill := func(list []Socket) {
		for i := range list {
			s := &list[i]
			if src.UserName != nil {
				s.User = src.UserName(s.UID)
			}
			if s.User == "" {
				s.User = strconv.Itoa(s.UID)
			}
			if o, ok := owners[s.Inode]; ok {
				s.PID, s.Program = o.pid, o.name
			} else if pid := extra[s.Inode]; pid > 0 {
				name, ok := comm[pid]
				if !ok {
					name = src.comm(pid)
					comm[pid] = name
				}
				if name != "" {
					s.PID, s.Program = pid, name
				}
			}
		}
	}
	fill(snap.Ports)
	fill(snap.Conns)
	SortSockets(snap.Ports)
	SortSockets(snap.Conns)
	snap.Ifaces = src.ifaces()
	snap.Gateways = src.gateways()
	snap.DNS = src.dns()
	return snap, nil
}

// SortSockets orders by local port, then protocol, address and peer, so the
// list does not shuffle between snapshots.
func SortSockets(list []Socket) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		switch {
		case a.Local.Port() != b.Local.Port():
			return a.Local.Port() < b.Local.Port()
		case a.Proto != b.Proto:
			return a.Proto < b.Proto
		case a.Local.Addr() != b.Local.Addr():
			return a.Local.Addr().Less(b.Local.Addr())
		case a.Remote != b.Remote:
			return a.Remote.Addr().Less(b.Remote.Addr()) || (a.Remote.Addr() == b.Remote.Addr() && a.Remote.Port() < b.Remote.Port())
		}
		return a.Inode < b.Inode
	})
}

// ParseSockets reads the text of /proc/net/tcp, tcp6, udp or udp6.
func ParseSockets(text, proto string) []Socket {
	var out []Socket
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) < 10 || !strings.HasSuffix(f[0], ":") {
			continue // the header, or a short line
		}
		local, ok1 := parseAddrPort(f[1])
		remote, ok2 := parseAddrPort(f[2])
		st, err := strconv.ParseInt(f[3], 16, 32)
		if !ok1 || !ok2 || err != nil {
			continue
		}
		uid, _ := strconv.Atoi(f[7])
		inode, _ := strconv.ParseUint(f[9], 10, 64)
		s := Socket{Proto: proto, Local: local, Remote: remote, St: int(st), UID: uid, Inode: inode}
		if proto == "TCP" {
			s.Listen = st == 10
		} else {
			s.Listen = remote.Port() == 0 // not connected to one peer
		}
		out = append(out, s)
	}
	return out
}

// parseAddrPort reads "0100007F:0035" or the 32-digit IPv6 form. The kernel
// prints each 32-bit word of the address as a number in its own byte order;
// tuidesk runs on little-endian machines (amd64, arm64), so the bytes of
// every word are reversed (ADR 0008).
func parseAddrPort(s string) (netip.AddrPort, bool) {
	host, port, ok := strings.Cut(s, ":")
	if !ok || (len(host) != 8 && len(host) != 32) {
		return netip.AddrPort{}, false
	}
	p, err := strconv.ParseUint(port, 16, 16)
	if err != nil {
		return netip.AddrPort{}, false
	}
	raw := make([]byte, 0, 16)
	for i := 0; i < len(host); i += 8 {
		w, err := strconv.ParseUint(host[i:i+8], 16, 32)
		if err != nil {
			return netip.AddrPort{}, false
		}
		raw = append(raw, byte(w), byte(w>>8), byte(w>>16), byte(w>>24))
	}
	addr, _ := netip.AddrFromSlice(raw)
	if addr.Is4In6() {
		addr = addr.Unmap() // ::ffff:10.0.0.5 is an IPv4 peer on an IPv6 socket
	}
	return netip.AddrPortFrom(addr, uint16(p)), true
}

type owner struct {
	pid  int
	name string
}

// maxFDs bounds how many open files of one process are looked at.
const maxFDs = 4096

func (src Source) comm(pid int) string {
	b, err := src.ReadFile(src.Root + "/" + strconv.Itoa(pid) + "/comm")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// owners finds which process holds each socket by reading the fd links of
// the processes this user may look into (its own; all of them for root).
func (src Source) owners() map[uint64]owner {
	out := map[uint64]owner{}
	names, err := src.ReadDir(src.Root)
	if err != nil {
		return out
	}
	for _, n := range names {
		pid, err := strconv.Atoi(n)
		if err != nil {
			continue
		}
		dir := src.Root + "/" + n + "/fd"
		fds, err := src.ReadDir(dir)
		if err != nil {
			continue // someone else's process
		}
		name := ""
		for i, fd := range fds {
			if i >= maxFDs {
				break
			}
			link, err := src.Readlink(dir + "/" + fd)
			if err != nil {
				continue
			}
			inode, ok := socketInode(link)
			if !ok {
				continue
			}
			if name == "" {
				name = src.comm(pid)
			}
			if o, dup := out[inode]; !dup || better(pid, o.pid) {
				out[inode] = owner{pid, name}
			}
		}
	}
	return out
}

// better picks the process to show for a socket that several hold: the
// lowest PID (the parent that opened it), except that PID 1 loses to anyone.
// With systemd socket activation both systemd and the real server (sshd)
// hold the listening socket, and the server is the useful answer.
func better(pid, old int) bool {
	if pid == 1 || old == 1 {
		return old == 1
	}
	return pid < old
}

func socketInode(link string) (uint64, bool) {
	rest, ok := strings.CutPrefix(link, "socket:[")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseUint(strings.TrimSuffix(rest, "]"), 10, 64)
	return n, err == nil
}

// OwnersCommand lists every socket of every process; it is run with sudo.
// find is part of every Linux installation; errors about processes that
// ended meanwhile are dropped.
func OwnersCommand(root string) []string {
	return []string{"sh", "-c", "find " + root + " -maxdepth 3 -path '" + root + "/[0-9]*/fd/*' -lname 'socket:*' -printf '%p %l\\n' 2>/dev/null; true"}
}

// ParseOwners reads the output of OwnersCommand: "/proc/812/fd/3
// socket:[66560]" per line. It returns inode → PID.
func ParseOwners(out, root string) map[uint64]int {
	m := map[uint64]int{}
	for _, line := range strings.Split(out, "\n") {
		path, link, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		rest, ok := strings.CutPrefix(path, root+"/")
		if !ok {
			continue
		}
		pidText, _, _ := strings.Cut(rest, "/")
		pid, err := strconv.Atoi(pidText)
		inode, ok := socketInode(link)
		if err != nil || !ok {
			continue
		}
		if old, dup := m[inode]; !dup || better(pid, old) {
			m[inode] = pid
		}
	}
	return m
}

func (src Source) readTrim(path string) string {
	b, err := src.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func (src Source) ifaces() []Iface {
	names, err := src.ReadDir(src.Sys)
	if err != nil {
		return nil
	}
	var out []Iface
	byIndex := map[int]int{}
	for _, n := range names {
		d := src.Sys + "/" + n
		flagText := src.readTrim(d + "/flags")
		if flagText == "" {
			continue // "bonding_masters" and the like are not interfaces
		}
		flags, _ := strconv.ParseUint(strings.TrimPrefix(flagText, "0x"), 16, 32)
		it := Iface{Name: n, Up: flags&0x1 != 0, Loopback: flags&0x8 != 0, Link: src.readTrim(d + "/operstate"), MAC: src.readTrim(d + "/address")}
		it.Index, _ = strconv.Atoi(src.readTrim(d + "/ifindex"))
		it.MTU, _ = strconv.Atoi(src.readTrim(d + "/mtu"))
		if sp, err := strconv.Atoi(src.readTrim(d + "/speed")); err == nil && sp > 0 {
			it.Speed = sp
		}
		it.Rx, _ = strconv.ParseUint(src.readTrim(d+"/statistics/rx_bytes"), 10, 64)
		it.Tx, _ = strconv.ParseUint(src.readTrim(d+"/statistics/tx_bytes"), 10, 64)
		if it.MAC == "00:00:00:00:00:00" {
			it.MAC = ""
		}
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Index < out[j].Index })
	for i, it := range out {
		byIndex[it.Index] = i
	}
	if src.Addrs != nil {
		addrs, _ := src.Addrs()
		for _, a := range addrs {
			if i, ok := byIndex[a.Index]; ok {
				out[i].Addrs = append(out[i].Addrs, a.Prefix)
			}
		}
	}
	return out
}

func (src Source) gateways() []Gateway {
	var out []Gateway
	// IPv4: Iface Destination Gateway Flags ... (words in host byte order).
	for _, line := range strings.Split(src.readTrim(src.Root+"/net/route"), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || f[1] != "00000000" {
			continue
		}
		flags, _ := strconv.ParseUint(f[3], 16, 32)
		if flags&0x2 == 0 { // RTF_GATEWAY
			continue
		}
		if ap, ok := parseAddrPort(f[2] + ":0"); ok {
			out = append(out, Gateway{ap.Addr(), f[0]})
		}
	}
	// IPv6: dest plen src plen nexthop metric ref use flags iface, with the
	// addresses written in plain order.
	for _, line := range strings.Split(src.readTrim(src.Root+"/net/ipv6_route"), "\n") {
		f := strings.Fields(line)
		if len(f) < 10 || f[1] != "00" || strings.Trim(f[0], "0") != "" || strings.Trim(f[4], "0") == "" || len(f[4]) != 32 {
			continue
		}
		raw := make([]byte, 16)
		ok := true
		for i := range raw {
			b, err := strconv.ParseUint(f[4][2*i:2*i+2], 16, 8)
			raw[i], ok = byte(b), ok && err == nil
		}
		if addr, _ := netip.AddrFromSlice(raw); ok {
			out = append(out, Gateway{addr, f[9]})
		}
	}
	return out
}

func (src Source) dns() []string {
	for _, p := range src.Resolv {
		b, err := src.ReadFile(p)
		if err != nil {
			continue
		}
		var out []string
		for _, line := range strings.Split(string(b), "\n") {
			if f := strings.Fields(line); len(f) >= 2 && f[0] == "nameserver" {
				out = append(out, f[1])
			}
		}
		return out
	}
	return nil
}

// Reach says who can connect to a listening address.
type Reach int

const (
	// ReachLocal: only programs on this computer.
	ReachLocal Reach = iota
	// ReachIface: other computers, through one interface.
	ReachIface
	// ReachAny: other computers, through every interface.
	ReachAny
)

// ReachOf classifies the address a socket listens on. iface is the
// interface that owns the address (ReachIface; "" when none matches). A
// firewall may still block the port: that is not looked at here.
func ReachOf(addr netip.Addr, ifs []Iface) (r Reach, iface string) {
	switch {
	case addr.IsLoopback():
		return ReachLocal, ""
	case addr.IsUnspecified():
		return ReachAny, ""
	}
	for _, it := range ifs {
		for _, p := range it.Addrs {
			if p.Addr() == addr {
				if it.Loopback {
					return ReachLocal, it.Name
				}
				return ReachIface, it.Name
			}
		}
	}
	return ReachIface, ""
}

// services names the ports people meet most often on a server. It is only a
// hint for when the program itself cannot be seen.
var services = map[uint16]string{
	21: "ftp", 22: "ssh", 23: "telnet", 25: "mail", 53: "dns", 67: "dhcp", 68: "dhcp", 80: "http", 111: "rpcbind",
	123: "ntp", 139: "samba", 443: "https", 445: "samba", 514: "syslog", 631: "printing", 873: "rsync", 2049: "nfs",
	3306: "mysql", 5353: "mdns", 5432: "postgresql", 5900: "vnc", 6379: "redis", 8080: "http", 8443: "https",
	9090: "prometheus", 9100: "node exporter", 27017: "mongodb",
}

// ServiceName is the usual use of a port ("" = no common one).
func ServiceName(port uint16) string { return services[port] }

// Match reports whether a socket matches a filter typed by the user: every
// word must be found in the port, protocol, addresses, user or program.
func Match(s Socket, query string) bool {
	hay := strings.ToLower(strings.Join([]string{
		strconv.Itoa(int(s.Local.Port())), s.Proto, s.Local.String(), s.Remote.String(), s.User, s.Program,
		strconv.Itoa(s.PID), ServiceName(s.Local.Port()),
	}, " "))
	for _, w := range strings.Fields(strings.ToLower(query)) {
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}

// MatchIface is Match for an interface.
func MatchIface(it Iface, query string) bool {
	parts := []string{it.Name, it.MAC, it.State()}
	for _, p := range it.Addrs {
		parts = append(parts, p.String())
	}
	hay := strings.ToLower(strings.Join(parts, " "))
	for _, w := range strings.Fields(strings.ToLower(query)) {
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}
