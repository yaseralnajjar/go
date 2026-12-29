// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Fork starts processes with more than four files. The child shares the memory of
// the parent until it calls exec, so it must not release anything.
package main

import (
	"io"
	"os"
	"os/exec"

	"progs/live"
)

func round(i int) {
	if i%50 != 0 {
		return // a process takes much longer than anything else here
	}
	r, w, err := os.Pipe()
	live.Check(err == nil, "Pipe")
	cmd := exec.Command("/bin/sh", "-c", "echo text >&5")
	cmd.ExtraFiles = []*os.File{w, w, w, w}
	live.Check(cmd.Run() == nil, "Run")
	w.Close()
	live.Churn()
	out, err := io.ReadAll(r)
	r.Close()
	live.Check(err == nil && string(out) == "text\n", "output of the process")
}

func main() { live.Main("fork", round) }
