// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcppaths

package main

import (
	"bufio"
	"encoding/json"
	"io"
	"path"
	"strings"
)

// Return the byte offsets a client needs to split each original path
// into directory, stem and extension without normalizing its bytes.
type components struct {
	File     int  `json:"file"`
	Ext      int  `json:"ext"`
	Absolute bool `json:"absolute"`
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
			raw := string(line)
			name := strings.TrimSuffix(raw, "\n")
			dir, file := path.Split(name)
			ext := path.Ext(file)
			reply := components{len(dir), len(name) - len(ext), path.IsAbs(name)}
			if err := enc.Encode(reply); err != nil {
				return -5
			}
			total += len(line)
		}
		if err == io.EOF {
			return total
		}
	}
}
