// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/objabi"
	"cmd/internal/src"
)

// No invalid extension may leave a partial sentinel in the importer.
// Every installed fact must reproduce the original canonical encoding.
func FuzzReadSentinel(f *testing.F) {
	initReleaseTestTypes()
	old := typecheck.Target
	defer func() { typecheck.Target = old }()
	pkg := types.NewPkg("sentinel.test", "test")
	name := func(sym string, t *types.Type) *ir.Name {
		x := ir.NewNameAt(src.NoXPos, pkg.Lookup(sym), t)
		x.Class = ir.PEXTERN
		return x
	}
	sentinel := name("Err", types.ErrorType)
	wrong := name("Other", types.Types[types.TSTRING])
	alias := name("Alias", types.ErrorType)
	alias.Sym().Linkname = "foreign"
	header := summaryMagic + string([]byte{objabi.OwnershipVersion})
	for _, body := range []string{"", "\x00", "\x01", "\x02x", "\x01xy", "\x80\x00", "\x01\xff", "\x04oops", "\x80\x01" + strings.Repeat("a", 128)} {
		f.Add(header + body)
	}
	f.Add("")
	f.Add(summaryMagic + "\x00\x00")
	f.Fuzz(func(t *testing.T, data string) {
		typecheck.Target = &ir.Package{}
		for _, x := range []*ir.Name{wrong, alias} {
			if ReadSentinel(strings.NewReader(data), x) == nil || len(typecheck.Target.OwnershipSentinels) > 0 {
				t.Fatal("accepted invalid symbol")
			}
		}
		body, ok := strings.CutPrefix(data, header)
		size, n := binary.Uvarint([]byte(body))
		valid := ok && n > 0 && size == uint64(len(body)-n) && (n == 1 || body[n-1] != 0)
		r := strings.NewReader(data)
		err := ReadSentinel(r, sentinel)
		text, installed := typecheck.Target.OwnershipSentinels[sentinel]
		if installed != valid || (err == nil) != valid {
			t.Fatalf("installed %t for %q, want %t: %v", installed, data, valid, err)
		}
		if valid {
			var b bytes.Buffer
			WriteSentinel(&b, sentinel)
			if r.Len() != 0 || text != body[n:] || b.String() != data {
				t.Fatalf("roundtrip failed for %q", data)
			}
		}
	})
}
