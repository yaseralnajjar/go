// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type key struct {
	Code int8
	ID   uint32
}

type value struct {
	Tag   uint16
	Delta int8
	Live  bool
	Round uint32
}

const keys = 4096
const rounds = 32

func main() {
	m := make(map[key]value)
	for round := range rounds {
		for i := range keys {
			k := key{int8(i), uint32((i * 37) % keys)}
			m[k] = value{uint16(k.ID), int8(i), i&1 == 0, uint32(round)}
		}
		if len(m) != keys {
			return
		}
		for i := range keys {
			k := key{int8(i), uint32((i * 37) % keys)}
			v, ok := m[k]
			if !ok || v.Tag != uint16(k.ID) || v.Delta != int8(i) || v.Live != (i&1 == 0) || v.Round != uint32(round) {
				return
			}
			if k.ID&3 == 0 {
				delete(m, k)
			}
		}
		if len(m) != 3*keys/4 {
			return
		}
	}
	clear(m)
	if len(m) == 0 {
		println("ok")
	}
}
