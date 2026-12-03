//go:build linux

package netinfo

import (
	"net/netip"
	"syscall"
	"unsafe"
)

// systemAddrs asks the kernel (rtnetlink, RTM_GETADDR) for the addresses of
// every interface. This is what package net does inside; doing it here
// keeps package net out of the lite build (ADR 0008).
func systemAddrs() ([]IfAddr, error) {
	tab, err := syscall.NetlinkRIB(syscall.RTM_GETADDR, syscall.AF_UNSPEC)
	if err != nil {
		return nil, err
	}
	msgs, err := syscall.ParseNetlinkMessage(tab)
	if err != nil {
		return nil, err
	}
	var out []IfAddr
	for i := range msgs {
		m := &msgs[i]
		if m.Header.Type == syscall.NLMSG_DONE {
			break
		}
		if m.Header.Type != syscall.RTM_NEWADDR || len(m.Data) < syscall.SizeofIfAddrmsg {
			continue
		}
		ifam := (*syscall.IfAddrmsg)(unsafe.Pointer(&m.Data[0]))
		attrs, err := syscall.ParseNetlinkRouteAttr(m)
		if err != nil {
			continue
		}
		// IFA_LOCAL is this side of a point-to-point link; IFA_ADDRESS is
		// the peer there and the address itself everywhere else.
		var local, address []byte
		for _, a := range attrs {
			switch a.Attr.Type {
			case syscall.IFA_LOCAL:
				local = a.Value
			case syscall.IFA_ADDRESS:
				address = a.Value
			}
		}
		if local == nil {
			local = address
		}
		if addr, ok := netip.AddrFromSlice(local); ok {
			out = append(out, IfAddr{Index: int(ifam.Index), Prefix: netip.PrefixFrom(addr, int(ifam.Prefixlen))})
		}
	}
	return out, nil
}
