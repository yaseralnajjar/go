// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpjson && tcpalarms

package main

import (
	"context"
	"time"
)

type receipt struct {
	Delay int64 `json:"delay"`
	Fired bool  `json:"fired"`
}

// Each line requests a relative alarm. Reject invalid durations and
// waits over one second so an outstanding request cannot stall shutdown.
func checkReceipt(line []byte) receipt {
	if len(line) > 0 && line[len(line)-1] == '\n' {
		line = line[:len(line)-1]
	}
	d, err := time.ParseDuration(string(line))
	if err != nil || d > time.Second {
		return receipt{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	<-ctx.Done()
	return receipt{int64(d), ctx.Err() == context.DeadlineExceeded}
}
