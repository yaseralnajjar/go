// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"encoding/json"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

// Import the real standard library packages from a temporary command
// under their internal visibility boundary. Compare every pair of
// windows against an integer interval model, including empty windows.
func TestBorrowedAddressWindows(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import (
 "crypto/internal/fips140/alias"
 clock "crypto/internal/fips140deps/time"
 "time"
)

func main() {
 start:=clock.HighPrecisionNow()
 a:=make([]byte,8)
 for i:=0;i<=8;i++{
    for j:=i;j<=8;j++{
     for k:=0;k<=8;k++{
      for m:=k;m<=8;m++{
       overlap:=i<j && k<m && i<m && k<j
       if alias.AnyOverlap(a[i:j],a[k:m])!=overlap { println(i,j,k,m) }
       if alias.InexactOverlap(a[i:j],a[k:m])!=(overlap && i!=k) { println(i,j,k,m) }
      }
     }
    }
 }
 time.Sleep(time.Millisecond)
 println(clock.HighPrecisionNow()-start >= 1000000)
}`)
	const probe = "crypto/ownershipprobe"
	root := filepath.Join(testenv.GOROOT(t), "src")
	files := map[string]string{filepath.Join(root, probe, "main.go"): filepath.Join(dir, "main.go")}
	overlay := func() string {
		t.Helper()
		data, err := json.Marshal(map[string]map[string]string{"Replace": files})
		if err != nil {
			t.Fatal(err)
		}
		write(t, dir, "overlay.json", string(data))
		return "-overlay=" + filepath.Join(dir, "overlay.json")
	}
	for _, flag := range []string{"-gcflags=all=", "-gcflags=all=-N -l"} {
		if out, err := build(t, dir, "-ownership", flag, overlay(), probe); err != nil {
			t.Fatalf("build %q: %v\n%s", flag, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil || string(out) != "true\n" {
			t.Fatalf("run %q: %v %q", flag, err, out)
		}
	}
	const pkg = "crypto/internal/fips140deps/time"
	for _, tc := range []struct{ name, decl, want string }{
		{"redirect", "//go:linkname monoTime time.runtimeNano\nfunc monoTime() int64", "invalid monotonic clock declaration"},
		{"body", "//go:linkname monoTime\nfunc monoTime() int64{return 0}", "invalid monotonic clock declaration"},
		{"signature", "//go:linkname monoTime\nfunc monoTime() int", "invalid " + pkg + ".monoTime declaration"},
		{"extra", "//go:linkname monoTime\nfunc monoTime() int64\n//go:linkname other time.runtimeNano\nfunc other() int64", "cannot verify function other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "clock.go", "package time\nimport _ \"unsafe\"\nfunc HighPrecisionNow()int64{return int64(monoTime())}\n"+tc.decl+"\n")
			files[filepath.Join(root, pkg, "time.go")] = filepath.Join(dir, "clock.go")
			if out, err := build(t, dir, "-ownership", overlay(), probe); err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

func TestAddressUses(t *testing.T) {
	dir := setup(t)
	const header = `package main
import u "unsafe"
type Header struct { Data u.Pointer; Len int }
`
	write(t, dir, "main.go", header+`
func before(a,b []int) bool{
 return len(a)>0 && len(b)>0 && uintptr(u.Pointer(&a[0]))<uintptr(u.Pointer(&b[0]))
}
func main(){
 a:=make([]int,4)
 println(before(a,a[1:]),before(a[1:],a),before(a,a),before(a[:0],a))
}`)
	checkProfiles(t, dir, "true false false false\n")
	for _, tc := range []struct{ name, body string }{
		{"alias", "type P = u.Pointer"},
		{"defined", "type P u.Pointer"},
		{"retained", "func save(b []byte) uintptr {return uintptr(u.Pointer(&b[0]))}"},
		{"arithmetic", "func offset(b []byte) bool{return uintptr(u.Pointer(&b[0]))+1==uintptr(u.Pointer(&b[1]))}"},
		{"hidden", "func hidden[T any](p *T){if false {println(u.Pointer(p))}}"},
		{"converted", "func word(b []int) int {return *(*int)(u.Pointer(&b[0]))}"},
		{"shadow", "func uintptr(p u.Pointer) int {return 0};func f(b []byte) bool{return uintptr(u.Pointer(&b[0]))==uintptr(u.Pointer(&b[1]))}"},
		{"builtin", "func hide(b []byte){_ = u.SliceData(b)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", header+tc.body+"\nfunc main(){}")
			rejectProfilesWith(t, dir, `import of "unsafe" is unsupported`)
		})
	}
}
