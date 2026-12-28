// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Frames checks objects that the runtime makes and that keep an argument.
package main

import (
	"bytes"
	"log"
	"log/slog"
	"runtime"
	"strings"

	"progs/live"
)

// callersFrames is a variable, so that the compiler cannot use the body of the
// function in this package.
var callersFrames = runtime.CallersFrames

//go:noinline
func callers() []uintptr {
	pcs := make([]uintptr, 100)
	return pcs[:runtime.Callers(1, pcs)]
}

// names uses the array after the frames have ended.
//
//go:noinline
func names(pcs []uintptr) (list []string) {
	frames := runtime.CallersFrames(pcs)
	for {
		f, more := frames.Next()
		list = append(list, f.Function)
		if !more {
			return list
		}
	}
}

func round(i int) {
	pcs := callers()
	first := pcs[0]
	for range 3 {
		f, _ := callersFrames(pcs).Next()
		live.Check(f.Function == "main.callers", f.Function)
		live.Churn()
	}
	list := names(pcs)
	live.Churn()
	live.Check(pcs[0] == first, "array after the frames")
	live.Check(list[0] == "main.callers" && list[1] == "main.round", strings.Join(list, " "))

	var out bytes.Buffer
	log.New(&out, "", log.Lshortfile).Print("text ", i)
	live.Check(strings.HasPrefix(out.String(), "frames.go:"), out.String())
	out.Reset()
	slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{AddSource: true})).Info("text", "i", i)
	live.Churn()
	live.Check(strings.Contains(out.String(), "frames.go:"), out.String())
}

func main() { live.Main("frames", round) }
