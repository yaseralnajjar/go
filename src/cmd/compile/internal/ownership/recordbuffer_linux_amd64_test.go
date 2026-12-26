// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"fmt"
	"internal/testenv"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const bufferRecords = `package main
type row struct{ data []byte; n int }
func use(b []byte){println(len(b))}
func decide()bool{return true}
`

func TestRecordBufferTransfer(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"grow", `a,b:=row{make([]byte,1),1},row{make([]byte,2),2}
 a.data[0]=1
 b.data[0]=2
 for i:=range 7{a,b=b,a;a.data=append(a.data,byte(i))}
 if len(a.data)>0&&len(b.data)>0{println(a.data[0],b.data[0],len(a.data),len(b.data),a.n,b.n)}`, "2 1 6 4 2 1"},
		{"implicit zero", `a,b:=row{},row{}
 for i:=range 9{a,b=b,a;a.data=append(a.data,byte(i));a.n++}
 println(len(a.data),len(b.data),a.n,b.n)`, "5 4 5 4"},
		{"pointer and header", `type page struct{ data []byte;p *int }
 a,b:=&page{make([]byte,3),new(4)},&page{make([]byte,7),new(8)}
 if decide(){a,b=b,a}
 println(len(a.data),*a.p,len(b.data),*b.p)`, "7 8 3 4"},
		{"rotation", `a,b,c:=row{make([]byte,5),1},row{make([]byte,7),2},row{make([]byte,9),3}
 for range 4{a,b,c=b,c,a}
 println(len(a.data),a.n,len(b.data),b.n,len(c.data),c.n)`, "7 2 9 3 5 1"},
		{"refill", `a,b:=row{make([]byte,1),1},row{make([]byte,2),2}
 if decide(){a,b=b,row{make([]byte,7),3}}
 println(len(a.data),a.n,len(b.data),b.n)`, "2 2 7 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", bufferRecords+"func main(){"+tc.body+"}")
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}

func TestRecordBufferTransferReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"duplicate", "if decide(){a,b=a,a}"},
		{"moved", "if decide(){a=b};use(b.data)"},
		{"saved header", "defer use(a.data);if decide(){a,b=b,a}"},
		{"live view", "v:=a.data[:];if decide(){a,b=b,a};b.data=append(b.data,1);use(v)"},
		{"element", "v:=&b.data[0];if decide(){a,b=b,a};a.data=nil;println(*v)"},
		{"range", "for range a.data{a,b=b,a}"},
		{"capacity", "if decide(){a,b=b,a};println(cap(a.data))"},
		{"stale extent", "if decide(){a,b=b,a};println(a.data[7])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", bufferRecords+`func main(){
 a,b:=row{make([]byte,8),1},row{make([]byte,2),2}
 _=len(a.data)+len(b.data)
 `+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestFramePointerRotation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){
 p,q,r:=new(1),new(2),new(3)
 a,b:=make([]byte,9000),make([]byte,6000)
 for range 5{
  p,q,r=q,r,p
  a,b=b,a
  *p+=10
 }
 println(*p,*q,*r,len(a),len(b))
}`)
	checkProfiles(t, dir, "23 11 22 6000 9000\n")
}

func TestFramePointerRotationReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"duplicate", "p,q=q,q"},
		{"retained pointer", "v:=p;p,q=q,p;*q=4;println(*v)"},
		{"saved argument", "defer use(p);p,q=q,p"},
		{"captured address", "v:=&p;p,q=q,p;println(**v)"},
		{"foreign source", "p,q=q,r"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func use(p *int){println(*p)}
func main(){
 p,q,r:=new(1),new(2),new(3)
 a,b:=make([]byte,9000),make([]byte,6000)
 a,b=b,a
 `+tc.body+`
 println(*p,*q,*r,len(a),len(b))
}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestMixedRecordRotationRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type page [2048]int
type row struct{p *page;data []byte}
func main(){
a,b:=row{new(page),make([]byte,9000)}, row{new(page),make([]byte,12000)}
a.p[0]=1
b.p[0]=2
for range 3{a,b=b,a}
if a.p[0]==2&&b.p[0]==1&&len(a.data)==12000&&len(b.data)==9000{println("ok")}
}
`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
		var pages []uint64
		stats, err := readLedger(pipe, "ok\n", func(g generation, value uint64) {
			if g.size == 16384 {
				pages = append(pages, value)
			}
		})
		if err != nil {
			return err
		}
		slices.Sort(pages)
		if !slices.Equal(pages, []uint64{1, 2}) || stats.acquired != 4 || stats.released != 4 {
			return fmt.Errorf("retired page values %v, ledger %+v", pages, stats)
		}
		return nil
	})
}

func TestUniqCount(t *testing.T) {
	dir := streamProgram(t, "uniqcount")
	long := strings.Repeat("x\x00\xff", 65537)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		f, err := os.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		readFailure := testenv.Command(t, filepath.Join(dir, "app"))
		readFailure.Stdin = f
		out, err := readFailure.CombinedOutput()
		f.Close()
		if err != nil || string(out) != "uniqcount: read failed\n" {
			t.Fatalf("%v read failure: %v, got %q", flags, err, out)
		}
		for _, tc := range []struct{ input, want string }{
			{"", ""}, {"\n\n", "2\t\n"}, {"a\na\nb\na", "2\ta\n1\tb\n1\ta\n"},
			{"x\rx\nx\rx\nx\r", "2\tx\rx\n1\tx\r\n"},
			{strings.Repeat(long+"\n", 3) + "z\n" + long, "3\t" + long + "\n1\tz\n1\t" + long + "\n"},
			{strings.Repeat("a\nb\n", 8192), strings.Repeat("1\ta\n1\tb\n", 8192)},
		} {
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = strings.NewReader(tc.input)
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != tc.want {
				t.Fatalf("%v on %d bytes: %v, got %d bytes, want %d", flags, len(tc.input), err, len(out), len(tc.want))
			}
		}
	}
}

func TestUniqCountRelease(t *testing.T) {
	dir := streamProgram(t, "uniqcount")
	overlay := ledgerOverlay(t)
	line := strings.Repeat("x", 65539) + "\n"
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, fail := range []bool{false, true} {
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = strings.NewReader(strings.Repeat(line, 33))
			var log bytes.Buffer
			cmd.Stderr = &log
			want := "33\t" + line
			if fail {
				full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer full.Close()
				cmd.Stdout = full
				want = "uniqcount: write failed\n"
			} else {
				cmd.Stdout = &log
			}
			if err := cmd.Run(); err != nil {
				t.Fatalf("%v: %v", flags, err)
			}
			var fullBuffers int
			stats, err := readLedger(&log, want, func(g generation, _ uint64) {
				if g.size >= uint64(len(line)) {
					fullBuffers++
				}
			})
			if err != nil || fullBuffers < 2 || stats.peakBytes > 16*uint64(len(line)) {
				t.Fatalf("%v, failure %t: %+v, %v", flags, fail, stats, err)
			}
		}
	}
}
