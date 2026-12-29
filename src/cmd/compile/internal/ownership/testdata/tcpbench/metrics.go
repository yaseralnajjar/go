// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpmetrics

package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"syscall"
)

// Each line requests a fresh process snapshot. Include the request
// size so clients can detect replies delivered on the wrong connection.
type snapshot struct {
	Bytes     int    `json:"bytes"`
	PID       int    `json:"pid"`
	Group     int    `json:"group"`
	PeakRSS   int64  `json:"peak_kib"`
	OpenFiles uint64 `json:"open_files_limit"`
}

func transfer(fd int) int {
	r := bufio.NewReaderSize(descriptor(fd), 64)
	enc := json.NewEncoder(descriptor(fd))
	total := 0
	for {
		line, err := r.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return -4
		}
		if len(line) > 0 {
			var usage syscall.Rusage
			var limit syscall.Rlimit
			if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) != nil {
				return -5
			}
			if syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit) != nil {
				return -6
			}
			reply := snapshot{len(line), os.Getpid(), syscall.Getpgrp(), usage.Maxrss, limit.Cur}
			if err := enc.Encode(reply); err != nil {
				return -7
			}
			total += len(line)
		}
		if err == io.EOF {
			return total
		}
	}
}
