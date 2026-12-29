// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package endpoint

import "syscall"

func Accept(fd int) (int, syscall.Sockaddr, error) { return syscall.Accept4(fd, syscall.SOCK_CLOEXEC) }

func Port(fd int) int {
	a, e := syscall.Getsockname(fd)
	if e != nil {
		return -1
	}
	if ip, ok := a.(*syscall.SockaddrInet4); ok {
		if ip.Addr[0] == 127 && ip.Addr[3] == 1 {
			return ip.Port
		}
	}
	return -2
}
