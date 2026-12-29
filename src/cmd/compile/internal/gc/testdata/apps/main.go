// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// The program does ordinary kinds of work, again and again. It is written
// without regard to what the compiler can release. See TestLowerLifetimeApps.
package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"log"
	"os"
	"time"
)

// An app does one kind of work. What it writes depends only on n.
type app func(w io.Writer, n int) error

var apps = map[string]app{
	"words":      words,
	"csv":        table,
	"build":      build,
	"numbers":    numbers,
	"dates":      dates,
	"regexp":     links,
	"template":   invoice,
	"json":       document,
	"jsonstream": stream,
	"gzip":       compress,
	"digest":     digest,
	"lru":        lru,
	"tree":       tree,
	"trie":       trie,
	"queue":      queue,
	"workers":    workers,
	"group":      group,
	"cancel":     cancel,
	"timeout":    timeout,
	"errors":     failures,
	"recover":    recovered,
	"shapes":     shapes,
	"generics":   generics,
	"iterators":  iterators,
	"files":      files,
	"client":     client,
}

func main() {
	log.SetFlags(0)
	if len(os.Args) != 2 || apps[os.Args[1]] == nil {
		log.Fatal("usage: apps name")
	}
	if err := measure(apps[os.Args[1]]); err != nil {
		log.Fatal(err)
	}
}

const (
	shown  = 2   // rounds whose output is printed. The checksum covers the others.
	rounds = 100 // rounds that are measured
)

// measure prints what the rounds write to the standard output, and what they
// leave behind to the standard error.
func measure(run app) error {
	sum := sha256.New()
	for n := range shown {
		if err := run(io.MultiWriter(os.Stdout, sum), n); err != nil {
			return err
		}
	}
	repeat := func(times int) error {
		for n := range times {
			if err := run(sum, n); err != nil {
				return err
			}
		}
		time.Sleep(10 * time.Millisecond) // for goroutines that are about to end
		return nil
	}
	if err := repeat(rounds/2 + 1); err != nil { // to fill caches and pools
		return err
	}
	settle(0)
	before := liveObjects()
	if err := repeat(rounds); err != nil {
		return err
	}
	settle(before)
	fmt.Fprintf(os.Stderr, "leaves %.2f objects\n", float64(liveObjects()-before)/rounds)
	fmt.Printf("sum %x\n", sum.Sum(nil))
	return nil
}
