// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Lk_files writes some files, and finds and reads them again, as function files
// of testdata/apps does.
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"progs/live"
)

func files(w io.Writer, n int) (err error) {
	dir, err := os.MkdirTemp("", "apps")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()

	for i, name := range []string{"a.txt", "sub/b.txt", "sub/deep/c.log"} {
		name = filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(name), 0o777); err != nil {
			return err
		}
		if err := os.WriteFile(name, []byte(strings.Repeat("line\n", n%5+i)), 0o666); err != nil {
			return err
		}
	}
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		lines, err := countLines(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(w, filepath.ToSlash(rel), lines, filepath.Ext(path))
		return err
	})
	if err != nil {
		return err
	}
	_, err = os.ReadFile(filepath.Join(dir, "missing"))
	_, err = fmt.Fprintln(w, errors.Is(err, fs.ErrNotExist))
	return err
}

func countLines(name string) (lines int, err error) {
	f, err := os.Open(name)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		lines++
	}
	return lines, s.Err()
}

func round(i int) {
	if i%10 != 0 {
		return // system calls take longer than anything else here
	}
	var b strings.Builder
	err := files(&b, 0)
	live.Churn()
	live.Check(err == nil && b.String() == "a.txt 0 .txt\nsub/b.txt 1 .txt\nsub/deep/c.log 2 .log\ntrue\n", "files")
}

func main() { live.Main("lk_files", round) }
