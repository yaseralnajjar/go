// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync"

var m sync.Map
var mu sync.RWMutex
var pool sync.Pool
var once sync.Once
var wg sync.WaitGroup

func main() {
	once.Do(func() { m.Store("a", 1) })
	wg.Go(func() { mu.Lock(); pool.Put(2); mu.Unlock() })
	wg.Wait()
	v, ok := m.Load("a")
	mu.RLock()
	if ok && v.(int) == 1 {
		println("ok")
	}
	mu.RUnlock()
}
