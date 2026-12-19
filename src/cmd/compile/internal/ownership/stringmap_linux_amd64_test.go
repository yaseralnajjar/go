// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

// A parked worker still owns the table when main prints. Cancellation
// must release it, even after a clear and a second growth sequence.
func TestStringMapWorkerCleanup(t *testing.T) {
	for _, size := range []int{16, 193} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			dir := setup(t)
			var src strings.Builder
			src.WriteString(`package main
func worker(c chan int){
	m:=make(map[string]int)
	for i:=range 2 {
		if i!=0{clear(m)}
`)
			for i := range size {
				fmt.Fprintf(&src, "m[\"entry-%d\"]=%d+i\n", i, i)
			}
			fmt.Fprintf(&src, `}
	c<-m["entry-%d"]
	<-c
}
func main(){c:=make(chan int);go worker(c);v:=<-c;if v==%d{println("pass")}}`, size-1, size)
			write(t, dir, "main.go", src.String())
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				app := filepath.Join(dir, "app")
				if size == 16 {
					checkWorkerPools(t, app, 0, 1)
					continue
				}
				checkWorkerPools(t, app, 0, 0)
				testenv.MustHaveExecPath(t, "strace")
				path := filepath.Join(dir, "trace")
				if out, err := testenv.Command(t, "strace", "-qq", "-e", "trace=mmap,munmap,write", "-o", path, app).CombinedOutput(); err != nil || string(out) != "pass\n" {
					t.Fatalf("trace: %v %s", err, out)
				}
				checkWorkerMappings(t, path, 2, 1, 16<<10, 16<<10)
			}
		})
	}
}

// The range key lent to Copy belongs to the source. Each map must
// keep an independent copy, including after the source has been cleared.
func TestMapBorrowCopyKey(t *testing.T) {
	dir := setup(t)
	key := strings.Repeat("q", 16384)
	write(t, dir, "main.go", fmt.Sprintf(`package main
import "maps"
const key=%q
func put(m map[string]int,k string){m[k]=27}
func copyKey()int{
    src:=make(map[string]int)
    dst:=make(map[string]int)
    put(src,key)
    maps.Copy(dst,src)
    clear(src)
    return dst[key]
}
func main(){if copyKey()==27{println("pass")}}
`, key))
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 -1 -2 write", len(key), len(key))
	}
}
