// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

func TestReverseCursor(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/groups.go", `package leaf
func LongestRun(s string)int{
 longest:=0
 for end:=len(s);end>0;{
  start:=end-1
  for start>0&&s[start-1]==s[start]{start--}
  longest=max(longest,len(s[start:end]))
  end=start
 }
 return longest
}
func Sum(p []byte)int{
 n:=len(p)
 total:=0
 for n>0{
  end:=n
  n--
  if p[n]==0{continue}
  for n>=1{
   if p[n-1]==0{break}
   n=n-1
  }
  for _,b:=range p[n:end]{total+=int(b)}
 }
 return total
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 p:=[]byte{1,2,0,3,0,4,5}
 println(leaf.LongestRun(""),leaf.LongestRun("a"),leaf.LongestRun("aaabbc"),leaf.Sum(p),leaf.Sum(nil))
}`)
	checkProfiles(t, dir, "0 1 3 15 0\n")
}

func TestRejectReverseCursor(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"empty", "n:=len(p);return p[n-1]"},
		{"nonnegative", "n:=len(p);if n>=0{return p[n-1]}"},
		{"wrong edge", "n:=len(p);if n>0{return 0};return p[n-1]"},
		{"bypassed", "n:=len(p);if flag||n>0{return p[n-1]}"},
		{"stale guard", "n:=len(p);if n>0{n--;return p[n-1]}"},
		{"stale loop", "n:=len(p);for n>0{n--;n--;return p[n]}"},
		{"stale end", "end:=len(p);if end>0{start:=end-1;end=0;return byte(len(p[start:end]))}"},
		{"changed header", "n:=len(p);if n>0{p=p[:0];return p[n-1]}"},
		{"overshoot", "n:=len(p);if n>0{lo:=n-1;lo+=2;return byte(len(p[lo:n]))}"},
		{"other header", "n:=len(q);if n>0{return p[n-1]}"},
		{"unsafe branch", "n:=len(p);if n>0{lo:=n-1;if flag{lo=-1};return byte(len(p[lo:n]))}"},
		{"modified endpoint", "n:=len(p);if n>0{end:=n;n--;end=0;return byte(len(p[n:end]))}"},
		{"parallel update", "n:=len(p);if n>0{end:=n;n,end=n-1,0;return byte(len(p[n:end]))}"},
		{"zero in loop", "n:=len(p);for n>0{n--;if flag{continue};return p[n-1]}"},
		{"larger step", "n:=len(p);if n>0{n-=2;return p[n]}"},
		{"zero on backedge", "n:=len(p);for n>=0{if flag{n--;continue};return p[n-1]}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func read(p,q []byte,flag bool)byte{`+tc.body+`;return 0}
func main(){p:=make([]byte,3);q:=make([]byte,8);println(read(p,q,true))}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestTac(t *testing.T) {
	dir := streamProgram(t, "tac")
	long := strings.Repeat("x\x00", 200000)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, tc := range []struct{ input, want string }{
			{"", ""}, {"\n", "\n"}, {"abc", "abc"}, {"a\nb\n", "b\na\n"}, {"a\nb", "ba\n"},
			{"a\n\n\xff\r\n", "\xff\r\n\na\n"},
			{"first\n" + long + "\nlast\n", "last\n" + long + "\nfirst\n"},
		} {
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = strings.NewReader(tc.input)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			got, err := cmd.Output()
			if err != nil || string(got) != tc.want || stderr.Len() != 0 {
				t.Fatalf("%v input length %d: got %d bytes, %v %s", flags, len(tc.input), len(got), err, stderr.Bytes())
			}
		}
	}
}
