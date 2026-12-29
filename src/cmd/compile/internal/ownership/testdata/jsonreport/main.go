// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command jsonreport emits one JSON validation result per input line.
// Exit status is 1 for invalid records and 2 for I/O errors.
package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
)

type result struct {
	Line  int  `json:"line"`
	Valid bool `json:"valid"`
}

func report() int {
	r := bufio.NewReader(os.Stdin)
	out := bufio.NewWriter(os.Stdout)
	w := json.NewEncoder(out)
	status := 0
	for line := 1; ; line++ {
		text, err := r.ReadString('\n')
		if err != nil && err != io.EOF {
			io.WriteString(os.Stderr, "jsonreport: read failed\n")
			status = 2
			break
		}
		if len(text) > 0 {
			valid := json.Valid([]byte(text))
			if !valid {
				status = 1
			}
			if w.Encode(result{line, valid}) != nil {
				io.WriteString(os.Stderr, "jsonreport: write failed\n")
				return 2
			}
		}
		if err == io.EOF {
			break
		}
	}
	if err := out.Flush(); err != nil {
		io.WriteString(os.Stderr, "jsonreport: write failed\n")
		return 2
	}
	return status
}

func main() { os.Exit(report()) }
