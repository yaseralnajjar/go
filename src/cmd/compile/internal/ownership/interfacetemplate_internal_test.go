// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"bytes"
	"strings"
	"testing"
)

func FuzzReadTemplate(f *testing.F) {
	for _, count := range []uint16{1, 2, 127, 128, 255, 65535} {
		var w bytes.Buffer
		writeTemplate(&w, int(count))
		data := w.String()
		f.Add(count, data)
		f.Add(count, data+"x")
		f.Add(count+1, data)
		f.Add(count, data[:len(data)-1])
		f.Add(count, data[:len(data)-1]+"\x80\x00")
	}
	f.Add(uint16(1), summaryMagic)
	f.Fuzz(func(t *testing.T, count uint16, data string) {
		var w bytes.Buffer
		writeTemplate(&w, int(count))
		r := strings.NewReader("prefix" + data)
		r.Seek(6, 0)
		ok, err := readTemplate(r, int(count))
		if ok != (data == w.String()) || ok && (err != nil || r.Len() != 0) {
			t.Fatalf("template %x arity %d: ok %t, err %v, remaining %d", data, count, ok, err, r.Len())
		}
		if !strings.HasPrefix(data, templateMagic) && (err != nil || r.Len() != len(data)) {
			t.Fatal("changed unrelated object extension")
		}
		if ok {
			fact, _ := readSummary(strings.NewReader(data), int(count))
			if fact != nil {
				t.Fatal("template treated as callable summary")
			}
		}
	})
}
