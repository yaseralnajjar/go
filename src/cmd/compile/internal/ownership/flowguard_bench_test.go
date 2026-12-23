// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Each decision selects a loan and a disjoint write. The comparison
// operand stays fixed across the function, but no decision is needed
// after the corresponding write. Measure the entire compiler so the
// independent lowered checks and integer stability queries are included.
func BenchmarkGuardedLoans(b *testing.B) {
	testenv.MustHaveGoBuild(b)
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		b.Skip("ownership runtime requires linux/amd64")
	}
	goTool := testenv.GoToolPath(b)
	for _, count := range []int{32, 128, 512} {
		dir := b.TempDir()
		var src strings.Builder
		src.WriteString("package bench\nfunc Sum(x int)int{a:=new(int);b:=new(int);var p *int\n")
		for i := range count {
			fmt.Fprintf(&src, "if x==%d{p=a}else{p=b};if x!=%d{*a++}else{*b++};*p++\n", i, i)
		}
		src.WriteString("return *a+*b}\n")
		if err := os.WriteFile(filepath.Join(dir, "bench.go"), []byte(src.String()), 0666); err != nil {
			b.Fatal(err)
		}
		for _, mode := range []string{"ordinary", "ownership"} {
			b.Run(fmt.Sprintf("%s/%d", mode, count), func(b *testing.B) {
				args := []string{"tool", "compile", "-complete", "-c", "1", "-p", "bench", "-o", "bench.a"}
				if mode == "ownership" {
					args = append(args, "-ownership")
				}
				args = append(args, "bench.go")
				for b.Loop() {
					cmd := testenv.Command(b, goTool, args...)
					cmd.Dir = dir
					cmd.Env = append(cmd.Environ(), "GOMAXPROCS=1", "GOAMD64=v1", "GOFLAGS=")
					if out, err := cmd.CombinedOutput(); err != nil {
						b.Fatalf("compile: %v %s", err, out)
					}
				}
			})
		}
	}
}
