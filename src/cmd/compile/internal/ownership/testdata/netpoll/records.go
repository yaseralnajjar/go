// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Decode big-endian counter records and stream the result as JSON.
// Only a complete record may become visible to the client.
package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"internal/poll"
	"io"
	"reflect"
	"syscall"
	"time"
)

type sample struct {
	Sequence uint32 `json:"sequence"`
	Received uint32 `json:"received"`
	Sent     uint32 `json:"sent"`
}

func serve(fd int) int {
	f := &poll.FD{Sysfd: fd, IsStream: true, ZeroReadIsEOF: true}
	if f.Init("tcp", true) != nil {
		syscall.Close(fd)
		return -2
	}
	defer f.Close()
	if f.SetDeadline(time.Now().Add(10*time.Second)) != nil {
		return -3
	}
	r := bufio.NewReader(f)
	enc := json.NewEncoder(f)
	buf := make([]byte, 4)
	var record sample
	v := reflect.ValueOf(&record).Elem()
	total := 0
	for {
		for i := range v.NumField() {
			n, err := io.ReadFull(r, buf)
			total += n
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return total
			}
			if err != nil {
				return -4
			}
			v.Field(i).SetUint(uint64(binary.BigEndian.Uint32(buf)))
		}
		if enc.Encode(record) != nil {
			return -5
		}
	}
}
