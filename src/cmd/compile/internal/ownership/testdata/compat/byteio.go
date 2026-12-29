// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "bytes"

func main() {
	var b bytes.Buffer
	b.WriteString("a:bc")
	r := bytes.NewReader(b.Bytes())
	if c, err := r.ReadByte(); err != nil || c != 'a' {
		return
	}
	count := 0
	for part := range bytes.SplitSeq(b.Bytes(), []byte(":")) {
		count += len(part)
	}
	if count == 3 && r.Len() == 3 {
		println("ok")
	}
}
