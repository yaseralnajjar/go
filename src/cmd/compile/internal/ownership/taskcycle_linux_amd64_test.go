// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"testing"
)

func TestJoinedStackLifetime(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"one", `for range 1024{wg.Go(add);wg.Wait()};if count.Load()==42*1024{println("pass")}`, "A B -B write -A"},
		{"wide", `for range 2048{wg.Go(add)};wg.Wait();if count.Load()==42*2048{println("pass")}`, "A B -B write -A"},
		{"nested", `for range 32{for range 129{wg.Go(add)};wg.Wait()};if count.Load()==42*32*129{println("pass")}`, "A B -B write -A"},
		{"nested return", `for i:=range 8{for range 129{wg.Go(add)};wg.Wait();if i==3&&count.Load()==42*4*129{println("pass");return}}`, "A B write -B -A"},
		{"many", `for range 32{for range 64{wg.Go(add)};wg.Wait()};if count.Load()==42*32*64{println("pass")}`, "A B -B write -A"},
		{"return", `for i:=range 8{wg.Go(add);wg.Wait();if i==3&&count.Load()==168{println("pass");return}}`, "A B write -B -A"},
		{"break", `for i:=range 8{wg.Go(add);wg.Wait();if i==3{break}};if count.Load()==168{println("pass")}`, "A B -B write -A"},
		{"continue", `for i:=range 8{wg.Go(add);wg.Wait();if i!=7{continue};if count.Load()==336{println("pass")}}`, "A B write -B -A"},
		{"zero", `for range int(count.Load()){wg.Go(add);wg.Wait()};if count.Load()==0{println("pass")}`, "A write -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+"}")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.want)
			}
		})
	}
}

// No indexed message allocation is needed when the only possible
// destination is element zero. The allocation ledger would add binary
// records to stderr for any acquisition, resize or release.
func TestSingleWorkerResult(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", waitGroupSource+`
n:=int(count.Load())+1
if n>1{return}
var a [1]int
for round:=range 1024{
	for i:=range n{wg.Go(func(){a[i]=round+i})}
	wg.Wait()
}
if a[0]==1023{println("pass")}}`)
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("wanted only result marker: %v %q", err, out)
		}
	}
}
