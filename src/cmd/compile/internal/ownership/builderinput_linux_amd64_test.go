// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"io"
	"testing"
)

func TestBuilderInputRange(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Encode(s string)string{
 b:=make([]byte,0,3*len(s)/2)
 b=append(b,s...)
 return string(b)
}`)
	write(t, dir, "relay/relay.go", `package relay
import "example.org/check/leaf"
func Text(s string)string{return leaf.Encode(s)}`)
	write(t, dir, "main.go", `package main
import "example.org/check/relay"
func main(){println(relay.Text("first"),relay.Text("second"))}`)
	checkProfiles(t, dir, "first second\n")
	write(t, dir, "main.go", `package main
import "example.org/check/relay"
func show(s string){println(relay.Text(s))}
func main(){show("hello")}`)
	rejectProfilesWith(t, dir, "cannot prove the required upper bound on string length")
}

func TestWholeStringQuoting(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strconv"
func batch()bool{
 const input="a☃\xff\n"
 quoted:=strconv.Quote(input)
 ascii:=strconv.QuoteToASCII(input)
 graphic:=strconv.QuoteToGraphic(input)
 var first []byte
 first=strconv.AppendQuote(first,input)
 second:=make([]byte,0,1)
 second=strconv.AppendQuoteToASCII(second,input)
 third:=make([]byte,1)
 third[0]='!'
 third=strconv.AppendQuoteToGraphic(third,input)
 if quoted!="\"a☃\\xff\\n\""||ascii!="\"a\\u2603\\xff\\n\""||graphic!=quoted{return false}
 if string(first)!=quoted||string(second)!=ascii||string(third)!="!\"a☃\\xff\\n\""{return false}
 var runes []byte
 for range 16{runes=strconv.AppendQuoteRuneToASCII(runes,'☃')}
 return len(runes)==128
}
func main(){for range 8{if !batch(){return}};println("pass")}
`)
	checkProfiles(t, dir, "pass\n")
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		_, err := readLedger(in, "pass\n", func(generation, uint64) {})
		return err
	})
}
