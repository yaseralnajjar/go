// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpjson && !tcpdurations && !tcpalarms

package main

import "encoding/json"

type receipt struct {
	Bytes int  `json:"bytes"`
	Valid bool `json:"valid"`
}

// Each request is one line. A partial final line still gets a receipt.
// Count bytes consumed so the handler totals cover invalid input too.
func checkReceipt(line []byte) receipt {
	return receipt{len(line), json.Valid(line)}
}
