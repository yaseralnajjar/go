// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpjson && tcpdurations

package main

import "time"

type receipt struct {
	Timeout int64 `json:"timeout"`
	Valid   bool  `json:"valid"`
}

func checkReceipt(line []byte) receipt {
	if len(line) > 0 && line[len(line)-1] == '\n' {
		line = line[:len(line)-1]
	}
	d, err := time.ParseDuration(string(line))
	return receipt{int64(d), err == nil}
}
