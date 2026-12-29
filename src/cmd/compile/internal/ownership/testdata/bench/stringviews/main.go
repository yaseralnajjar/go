// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

// Both functions return views of the snapshot. Keep the calls eligible
// for inlining so the benchmark also measures the cost of preserving
// call boundaries in checked code.
func suffix[T ~string](s T, start int) T {
	if start >= 0 && start <= len(s) {
		return s[start:]
	}
	return s
}

func split[T ~string](s T) (T, T, bool) {
	if len(s) > 0 {
		return s[:1], s[1:], true
	}
	return s, s, false
}

func main() {
	var buf [256]byte
	for i := range buf {
		buf[i] = byte(i)
	}
	s := string(buf[:])
	buf[0]++
	// Each cycle includes the empty suffix. The two results must
	// account for every byte in the suffix, including the first.
	const cycles = 4096
	total := 0
	for i := range cycles * (len(buf) + 1) {
		start := i % (len(buf) + 1)
		t := suffix(s, start)
		a, b, ok := split(t)
		if !ok {
			if start != len(buf) || a != "" || b != "" {
				return
			}
			continue
		}
		if len(a) != 1 || a[0] != byte(start) {
			return
		}
		total += len(a) + len(b)
	}
	if total == cycles*len(buf)*(len(buf)+1)/2 {
		println("ok")
	}
}
