// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package toolexec lets a test that has a compiler linked into it take the
// place of the installed compiler in a build by the go command.
package toolexec

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"cmd/internal/hash"
)

// Run runs a tool for the go command, which has the running program as its
// -toolexec program. args are the arguments of the program. For the compiler,
// Run runs the program itself, with the environment variable compile set to 1.
func Run(args []string, compile string) error {
	cmd := exec.Command(args[0], args[1:]...)
	if strings.TrimSuffix(filepath.Base(args[0]), ".exe") == "compile" {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if len(args) == 2 && args[1] == "-V=full" {
			// The go command looks for the results of this compiler by this name.
			f, err := os.Open(exe)
			if err != nil {
				return err
			}
			defer f.Close()
			h := hash.New32()
			if _, err := io.Copy(h, f); err != nil {
				return err
			}
			fmt.Printf("compile version devel buildID=%x\n", h.Sum(nil))
			return nil
		}
		cmd = exec.Command(exe, args[1:]...)
		cmd.Env = append(os.Environ(), compile+"=1")
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
