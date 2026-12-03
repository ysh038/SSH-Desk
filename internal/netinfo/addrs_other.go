//go:build !linux

package netinfo

import "errors"

// systemAddrs has nothing to ask outside Linux (the development machine).
func systemAddrs() ([]IfAddr, error) {
	return nil, errors.New("interface addresses are read on Linux only")
}
