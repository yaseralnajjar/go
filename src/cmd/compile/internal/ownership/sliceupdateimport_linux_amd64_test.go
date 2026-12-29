// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const importedWriter = `package leaf
func letter(i int)byte{return byte(i+65)}
func add(b []byte,n int)[]byte{
 b=append(b,'[')
 for i:=0;i<n;i++{
  if i==3{return append(b,'!')}
  b=append(b,letter(i))
 }
 return append(b,']')
}
func Add(b []byte,n int)[]byte{return add(b,n)}
`

func TestImportedSliceUpdates(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", importedWriter)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Wrap(b []byte,n int)[]byte{return leaf.Add(b,n)}
func Render(n int)string{var b []byte;b=leaf.Add(b,n);return string(b)}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/mid"
func digit(i int)int{println(i);return i}
func main(){
 var b []byte
 b=mid.Wrap(b,digit(3))
 b=mid.Wrap(b,digit(4))
 println(string(b))
 a:=string(mid.Wrap(nil,2))
 c:=string(mid.Wrap(make([]byte,0,1),1))
 println(a,c,mid.Render(3))
}`)
	checkProfiles(t, dir, "3\n4\n[ABC][ABC!\n[AB] [A] [ABC]\n")
}

func TestImportedSliceUpdatesReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"indirect", "f:=leaf.Add;fp:=&f;b=(*fp)(b,3);println(len(b))"},
		{"expose capacity", "b=leaf.Add(b,3);println(cap(b))"},
		{"borrow", "b=leaf.Add(b,3);v:=b[:];b=leaf.Add(b,4);println(len(v))"},
		{"different owner", "var c []byte;c=leaf.Add(b,1);println(len(c))"},
		{"discard", "leaf.Add(b,3)"},
		{"defer", "defer leaf.Add(b,3)"},
		{"hidden alias", "b=leaf.Broken(b,3);println(len(b))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", importedWriter+`
func Broken(b []byte,n int)[]byte{
 b=append(b,byte(n))
 v:=b[:]
 b=append(b,1)
 println(len(v))
 return b
}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){var b []byte;`+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
