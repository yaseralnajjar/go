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
	"testing"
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
