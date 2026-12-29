// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Files works with files and directories, which have finalizers.
package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"progs/live"
)

var dir string

func round(i int) {
	if i%10 != 0 {
		return // system calls take longer than anything else here
	}
	name := filepath.Join(dir, "a", "b")
	live.Check(os.MkdirAll(name, 0o777) == nil, "MkdirAll")
	name = filepath.Join(name, "c.txt")
	live.Check(os.WriteFile(name, []byte("text"), 0o666) == nil, "WriteFile")

	entries, err := os.ReadDir(filepath.Dir(name))
	live.Check(err == nil && len(entries) == 1 && entries[0].Name() == "c.txt", "ReadDir")
	n := 0
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		n++
		return err
	})
	live.Check(err == nil && n == 4, "WalkDir")

	data, err := os.ReadFile(name)
	live.Churn()
	live.Check(err == nil && string(data) == "text", "ReadFile")
	live.Check(os.RemoveAll(filepath.Join(dir, "a")) == nil, "RemoveAll")
	_, err = os.ReadFile(name)
	live.Check(errors.Is(err, fs.ErrNotExist), "ReadFile of a missing file")
}

func main() {
	var err error
	dir, err = os.MkdirTemp("", "files")
	live.Check(err == nil, "MkdirTemp")
	live.Main("files", round)
	os.RemoveAll(dir)
}
