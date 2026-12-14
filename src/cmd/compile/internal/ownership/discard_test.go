// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestDiscardFailure(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func touch(p *int,i int)bool{
 *p++
 if i==0{panic(i)}
 return false
}
func read(s string,i int)byte{return s[i]}
func check(mode int)(n int){
 defer func(){if recover()!=nil{n+=10}}()
 if mode==0{
  touch(&n,0)
 }else if mode==1{
  for i:=range 3{
   touch(&n,1-i)
  }
 }else if mode==2{
  read("go",mode)
 }else{
  read("go",0)
  touch(&n,1)
 }
 n+=20
 return
}
func main(){
 if check(0)==11&&check(1)==12&&check(2)==10&&check(3)==21{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}
