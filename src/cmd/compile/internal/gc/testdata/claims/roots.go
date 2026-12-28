// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Roots walks over slices that the loop around replaces, as os.Root does with the
// parts of a path. The compiler turns the position in the slice into an integer.
package main

import (
	"errors"
	"io/fs"
	"os"

	"progs/live"
)

type part struct {
	name string
	size [4]int
}

//go:noinline
func parts(n int) []part {
	s := make([]part, n)
	for i := range s {
		s[i].name = string([]byte{byte('a' + i), '.'})
	}
	return s
}

// walk returns the names in s, but the first, and in what replaces it.
//
//go:noinline
func walk(s []part) string {
	names := ""
	for len(s) > 0 {
		for _, p := range s[1:] {
			live.Churn()
			names += p.name
			if p.size[0] != 0 {
				return ""
			}
		}
		if len(s)%2 == 0 {
			s = s[1:]
			continue
		}
		s = parts(len(s) - 1)
	}
	return names
}

var root *os.Root

func files() {
	f, err := root.OpenFile("d/link/file", os.O_RDWR|os.O_CREATE, 0o666)
	live.Check(err == nil, "OpenFile")
	live.Check(f.Close() == nil, "Close")
	info, err := root.Stat("d/link/../e/file")
	live.Check(err == nil && info.Name() == "file", "Stat")
	_, err = root.Open("d/e/none")
	live.Check(errors.Is(err, fs.ErrNotExist), "Open of a missing file")
	_, err = root.Open("../file")
	live.Check(err != nil, "Open of a file outside")
	err = root.MkdirAll("d/link/file/x/y", 0o777)
	e, ok := err.(*fs.PathError)
	live.Check(ok && e.Path == "d/e/file", "MkdirAll below a file")
}

func round(i int) {
	live.Check(walk(parts(5)) == "b.c.d.e."+"b.c.d."+"c.d."+"b.", "names")
	if i%10 == 0 {
		files()
	}
}

func main() {
	dir, err := os.MkdirTemp("", "roots")
	live.Check(err == nil, "MkdirTemp")
	root, err = os.OpenRoot(dir)
	live.Check(err == nil, "OpenRoot")
	live.Check(root.MkdirAll("d/e", 0o777) == nil, "MkdirAll")
	live.Check(root.Symlink("e", "d/link") == nil, "Symlink")
	live.Main("roots", round)
	root.Close()
	os.RemoveAll(dir)
}
