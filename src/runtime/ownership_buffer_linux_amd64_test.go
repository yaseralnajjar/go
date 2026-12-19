// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import (
	"bytes"
	"fmt"
	"internal/abi/ownershipabi"
	"internal/testenv"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"testing"
	"time"
)

// Compare the actual scheduler ring against a slice queue. Start full
// so that even short inputs exercise rotation and a wrapped tail.
func FuzzOwnershipBuffer(f *testing.F) {
	for _, n := range []uint16{1, 2, 3, 255, 256, 257, 341, 342, 1025} {
		ops := bytes.Repeat([]byte{1, 0, 1, 0, 0, 1, 1}, int(n))
		f.Add(n, ops)
		f.Add(n|1<<15, ops)
	}
	f.Fuzz(func(t *testing.T, size uint16, ops []byte) {
		if len(ops) > 8192 {
			return
		}
		n := 1 + int((size&0x7fff)-1)%1025
		var b runtime.OwnershipTestBuffer
		if size&0x8000 != 0 {
			b.InitInline(n)
		} else {
			b.Init(n)
		}
		defer func() {
			if !b.Free() {
				t.Fatal("ring still live after release")
			}
		}()
		q := make([]uint64, n)
		for i := range q {
			q[i] = uint64(i)
			b.Push(q[i])
		}
		for i, op := range ops {
			next := uint64(n + i)
			switch {
			case len(q) == 0:
				b.Push(next)
				q = append(q, next)
			case op&1 == 0:
				if got := b.Pop(); got != q[0] {
					t.Fatalf("pop %d: got %d, want %d", i, got, q[0])
				}
				q = q[1:]
			case len(q) == n:
				if got := b.Replace(next); got != q[0] {
					t.Fatalf("replace %d: got %d, want %d", i, got, q[0])
				}
				q = append(q[1:], next)
			default:
				b.Push(next)
				q = append(q, next)
			}
			if b.Len() != len(q) {
				t.Fatalf("step %d: length %d, want %d", i, b.Len(), len(q))
			}
		}
		for i, want := range q {
			if got := b.Pop(); got != want {
				t.Fatalf("drain %d: got %d, want %d", i, got, want)
			}
		}
	})
}

func TestOwnershipBufferTransitions(t *testing.T) {
	const key = "GO_TEST_OWNERSHIP_BUFFER_INVALID"
	if kind := os.Getenv(key); kind != "" {
		var b runtime.OwnershipTestBuffer
		fmt.Fprintln(os.Stderr, "armed")
		switch kind {
		case "too large":
			b.Init(ownershipabi.MaxBuffered + 1)
		case "empty":
			b.Init(1)
			b.Pop()
		case "unbuffered":
			b.Init(0)
			b.Push(1)
		case "full":
			b.Init(1)
			b.Push(1)
			b.Push(2)
		case "partial rotation":
			b.Init(2)
			b.Push(1)
			b.Replace(2)
		case "initialize twice":
			b.Init(257)
			b.Init(1)
		case "release twice":
			b.Init(1025)
			b.Free()
			b.Free()
		case "after release":
			b.Init(1025)
			b.Free()
			b.Push(1)
		}
		return
	}
	for _, kind := range []string{"too large", "empty", "unbuffered", "full", "partial rotation", "initialize twice", "release twice", "after release"} {
		t.Run(kind, func(t *testing.T) {
			cmd := testenv.Command(t, os.Args[0], "-test.run=^TestOwnershipBufferTransitions$")
			cmd.Env = append(os.Environ(), key+"="+kind)
			out, err := cmd.CombinedOutput()
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || string(out) != "armed\n" {
				t.Fatalf("want ownership fatal exit: %v, %q", err, out)
			}
		})
	}
}

// Check per-producer order independently of which producer wins a slot.
// Retrying belongs to the test harness. A checked program hands a missed
// attempt to its scheduler instead.
func TestOwnershipConcurrentBuffer(t *testing.T) {
	const producers, n = 8, 4096
	for _, capacity := range []int{1, 3, 256, 257, 1025} {
		t.Run(fmt.Sprint(capacity), func(t *testing.T) {
			var b runtime.OwnershipTestBuffer
			b.InitInline(capacity)
			var group sync.WaitGroup
			ctx := t.Context()
			t.Cleanup(func() {
				group.Wait()
				if !b.Free() {
					t.Error("buffer still live")
				}
			})
			for id := range producers {
				group.Go(func() {
					for i := range n {
						for {
							if _, ok := b.Try(uint64(id*n+i), true); ok {
								break
							}
							if ctx.Err() != nil {
								return
							}
							runtime.Gosched()
						}
					}
				})
			}
			deadline := time.Now().Add(30 * time.Second)
			var next [producers]int
			for range producers * n {
				if n, ok := b.TryCount(); ok && (n < 0 || n > capacity) {
					t.Fatalf("count %d outside [0,%d]", n, capacity)
				}
				var v uint64
				for {
					var ok bool
					v, ok = b.Try(0, false)
					if ok {
						break
					}
					if time.Now().After(deadline) {
						t.Fatalf("buffer stalled with counts %v", next)
					}
					runtime.Gosched()
				}
				id := v / n
				if id >= producers || int(v%n) != next[id] {
					t.Fatalf("message %d out of order with counts %v", v, next)
				}
				next[id]++
			}
			group.Wait()
			if b.Len() != 0 {
				t.Fatal("messages left in buffer")
			}
		})
	}
}

// Vary failed attempts as well as successful ones. In particular,
// failed sends may never displace a message at a wrapped head.
func FuzzOwnershipTransfer(f *testing.F) {
	for _, n := range []uint16{0, 1, 2, 3, 255, 256, 257, 1025} {
		f.Add(n, bytes.Repeat([]byte{1, 1, 0, 1, 0, 1, 1, 1, 0, 0}, int(n)+1))
	}
	f.Fuzz(func(t *testing.T, size uint16, ops []byte) {
		if len(ops) > 16384 {
			return
		}
		n := int(size) % 1026
		var b runtime.OwnershipTestBuffer
		b.InitInline(n)
		defer b.Free()
		if !b.BusyCount() {
			t.Fatal("query stole a busy ring")
		}
		var q []uint64
		for i, op := range ops {
			sending := op&1 != 0
			word := uint64(i + 1)
			if !sending {
				word = 0
			}
			got, ok := b.Try(word, sending)
			want := word
			ready := false
			if sending && len(q) < n {
				q = append(q, word)
				want, ready = 0, true
			} else if !sending && len(q) != 0 {
				want, ready = q[0], true
				q = q[1:]
			}
			if count, claimed := b.TryCount(); !claimed || count != len(q) {
				t.Fatalf("step %d: query returned %d, %t, want %d, true", i, count, claimed, len(q))
			}
			if got != want || ok != ready || b.Len() != len(q) {
				t.Fatalf("step %d: got (%d,%t) len %d, want (%d,%t) len %d", i, got, ok, b.Len(), want, ready, len(q))
			}
		}
	})
}
