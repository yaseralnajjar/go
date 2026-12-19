// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"path/filepath"
	"testing"
)

// The source grows through three mappings. A dense copy into an empty
// destination should need only the final size. Freeing the source must
// leave the destination usable through the deferred read.
func TestIntMapCopyLifetime(t *testing.T) {
	for _, tc := range []struct{ name, imports, copy string }{
		{"generic", `import "maps"`, "maps.Copy(dst,src)"},
		{"local", "", "for k,v:=range src{dst[k]=v}"},
		{"forward", `import "example.org/check/leaf"`, "leaf.Copy(dst,src)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func Copy(dst,src map[int]int){for k,v:=range src{dst[k]=v}}`)
			write(t, dir, "main.go", fmt.Sprintf(`package main
%s
func verify(m map[int]int){
	if len(m)==513&&m[42]==-9&&m[512]==1536{println("pass")}
}
func main(){
	src:=make(map[int]int)
	for i:=range 513{src[i]=3*i}
	dst:=make(map[int]int)
	defer verify(dst)
	%s
	dst[42]=-9
	if src[42]!=126{clear(dst)}
	clear(src)
}`, tc.imports, tc.copy))
			checkProfiles(t, dir, "pass\n")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 -1 3 -2 4 -3 write -4", 14<<10, 28<<10, 56<<10, 56<<10)
			}
		})
	}
}

func TestIntMapCopyMerge(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "maps"
type Key int16
type Value int8
type Dict map[Key]Value
func main(){
	src:=make(Dict)
	for i:=range 1024{src[Key(i-513)]=Value(i)}
	for i:=range 1011{delete(src,Key(i-513))}
	var zero Dict
	dst:=make(map[Key]Value)
	maps.Copy(dst,zero)
	maps.Copy(dst,src)
	if len(dst)!=13||!maps.Equal(dst,src){return}
	dst[-1]=-12
	dst[510]=7
	maps.Copy(dst,src)
	if len(dst)!=14||dst[-1]!=-12||dst[510]!=-1{return}
	src[510]=4
	clear(src)
	if dst[510]==-1{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

// Nearly identical bodies can observe a side effect, change the
// element type, combine entries, or take a different control edge.
func TestIntMapCopyShape(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){
	a:=map[int]int{2:9,3:8}
	b:=map[int]int{2:4}
	for k,v:=range a{b[k]+=v}
	if b[2]!=13||b[3]!=8{return}
	for k,v:=range a{b[v]=k}
	if b[9]!=2||b[8]!=3{return}
	count:=0
	for k,v:=range a{count++;b[k]=v}
	if count!=2||b[2]!=9{return}
	for k,v:=range a{if k==2{continue};b[k]=v+1}
	if b[2]!=9||b[3]!=9{return}
	c:=make(map[int]bool)
	for k,v:=range a{c[k]=v==8}
	if !c[2]&&c[3]{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}
