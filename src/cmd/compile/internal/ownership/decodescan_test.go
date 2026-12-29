// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

// Both escape introducers consume three bytes and emit two. Use
// different control flow in the validator and the writer deliberately.
const decodeProgram = `package main
func decode(s string) (string,bool) {
 count:=0
 for i:=0;i<len(s);{
  if s[i]!='!' {
   if s[i]!='#' {i++; continue}
  }
  count++
  if i+2>=len(s) || s[i+1]=='?' || s[i+2]=='?' {return "",false}
  i+=3
 }
 if count==0 {return s,true}
 dst:=make([]byte,len(s)-count)
 j:=0
 for i:=0;i<len(s);{
  switch s[i] {
  case '!','#':
   dst[j]=s[i+2]
   dst[j+1]=s[i+1]
   j+=2
   i+=3
  default:
   dst[j]=s[i]
   j++
   i++
  }
 }
 return string(dst),true
}
func show(s string){
 result,ok:=decode(s)
 println(ok,result)
}
func main(){
 show("")
 show("abc")
 show("!ab##c!")
 show("z#12!34")
 show("!ab##c")
 show("x!xy!")
 show("#x")
 show("#?x")
 show("!x?")
}`

func TestDecodeScan(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", decodeProgram)
	checkProfiles(t, dir, "true \ntrue abc\nfalse \ntrue z2143\ntrue bac#\nfalse \nfalse \nfalse \nfalse \n")
}

func TestDecodeScanReject(t *testing.T) {
	for _, tc := range []struct{ name, old, new string }{
		{"short guard", "i+2>=", "i+1>="},
		{"off by one", "i+2>=", "i+2>"},
		{"late guard", "i+2>=len(s) || s[i+1]=='?'", "s[i+1]=='?' || i+2>=len(s)"},
		{"extra read", "dst[j]=s[i+2]", "dst[j]=s[i+3]"},
		{"extra store", "dst[j+1]", "dst[j+2]"},
		{"missing class", "case '!','#':", "case '!':"},
		{"different stride", "j+=2\n   i+=3", "j+=2\n   i+=2"},
		{"different output", "j+=2", "j+=3"},
		{"negative count", "len(s)-count", "len(s)-4*count"},
		{"overflow", "len(s)-count", "len(s)-(1<<62)*count"},
		{"changed count", "dst:=make", "count++;dst:=make"},
		{"changed source", "dst:=make", "s=\"!\"; dst:=make"},
		{"changed destination", "j:=0", "dst=dst[:0];j:=0"},
		{"moved cursor", "dst[j+1]=s[i+1]", "i+=3;dst[j+1]=s[i+1]"},
		{"early break", "i++; continue", "i++;break"},
		{"skipped validation", "if i+2>=", "if s[i]=='!' {i+=3;continue}; if i+2>="},
		{"lookahead wrap", "i+2>=", "i+9223372036854775807>="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			src := strings.Replace(decodeProgram, tc.old, tc.new, 1)
			if src == decodeProgram {
				t.Fatal("mutation did not match")
			}
			write(t, dir, "main.go", src)
			rejectProfiles(t, dir)
		})
	}
}
