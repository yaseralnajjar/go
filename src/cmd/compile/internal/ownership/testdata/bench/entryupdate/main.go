// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const (
	keys   = 256
	stores = 65536
)

type counter[T ~int] struct {
	value, key, revision T
}

//go:noinline
func cell[T ~int](value, key, revision T) *counter[T] {
	p := new(counter[T])
	p.value = value
	p.key = key
	p.revision = revision
	return p
}

func main() {
	m := make(map[int]*counter[int])
	for i := range stores {
		k := i % keys
		p, ok := m[k]
		if !ok {
			m[k] = cell(i, k, 0)
			continue
		}
		if p.value != i-keys || p.key != k || p.revision != i/keys-1 {
			return
		}
		m[p.key] = cell(p.value+keys, p.key, p.revision+1)
	}
	for k := range keys {
		p := m[k]
		if p == nil || p.value != stores-keys+k || p.revision != stores/keys-1 {
			return
		}
		delete(m, p.key)
	}
	if len(m) == 0 {
		println("ok")
	}
}
