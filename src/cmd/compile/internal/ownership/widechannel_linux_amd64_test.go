// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"fmt"
	"internal/abi/ownershipabi"
	"internal/testenv"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Each launch uses all seven argument slots. Wake the workers in reverse
// order so that older selectors are still waiting on channels with the
// same low byte. Every returned value identifies both a worker and an arm.
func TestDisjointWorkerChannels(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Receive(a,b,c,d,e,f <-chan *int, out chan<- int, id int) {
 select {
 case p:= <-a: out<-id+*p
 case p:= <-b: out<-id+*p+1
 case p:= <-c: out<-id+*p+2
 case p:= <-d: out<-id+*p+3
 case p:= <-e: out<-id+*p+4
 case p:= <-f: out<-id+*p+5
 }
}
`)
	var src strings.Builder
	src.WriteString("package main\nimport \"example.org/check/leaf\"\nimport \"sync\"\nfunc ready(){}\nfunc main(){\nvar wg sync.WaitGroup\n")
	// The first 128 groups leave their completion channels alive.
	// Later calls use slots on both sides of the old 512-channel limit.
	const workers = ownershipabi.InlineWorkers
	src.WriteString(strings.Repeat("wg.Go(ready);wg.Wait()\n", 128))
	for i := range workers {
		for j := range 6 {
			fmt.Fprintf(&src, "q%d:=make(chan *int)\n", i*7+j)
		}
		fmt.Fprintf(&src, "r%d:=make(chan int,%d)\n", i, i%3)
	}
	for i := range workers {
		src.WriteString("go leaf.Receive(")
		for j := range 6 {
			fmt.Fprintf(&src, "q%d,", i*7+j)
		}
		fmt.Fprintf(&src, "r%d,%d)\n", i, 10*i)
	}
	for i := workers - 1; i >= 0; i-- {
		arm := (i + 4) % 6
		fmt.Fprintf(&src, "p%d:=new(int);*p%d=%d;q%d<-p%d\n", i, i, 1000*i, i*7+arm, i)
	}
	for i := range workers {
		fmt.Fprintf(&src, "if <-r%d!=%d{return}\n", i, 1010*i+(i+4)%6)
	}
	src.WriteString("println(\"ok\")}\n")
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, "ok\n")

}

func TestWorkerChannelLimit(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func worker(a,b,c,d,e,f,g,h chan int){}
func main(){
 a:=make(chan int)
 b:=make(chan int)
 c:=make(chan int)
 d:=make(chan int)
 e:=make(chan int)
 f:=make(chan int)
 g:=make(chan int)
 h:=make(chan int)
 go worker(a,b,c,d,e,f,g,h)
}`)
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary build: %v %s", err, out)
	}
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
		t.Fatalf("expected rejection of an unrepresentable parameter count: %v %s", err, out)
	}
}

// A slot owns the contents of its buffer until a successful receive.
// On shutdown the table itself must outlive all queues and payloads.
func TestChannelTableLedger(t *testing.T) {
	overlay := ledgerOverlay(t)
	const program = `package main
func worker(a,b,c,d,e <-chan int, q chan<- *int, done chan<- int){
	for i:=range 2{p:=new(int);*p=i+41;q<-p}
	done<-7
	select{
	case <-a:
	case <-b:
	case <-c:
	case <-d:
	case <-e:
	}
}
func main(){
	a:=make(chan int)
	%s
	b:=make(chan int)
	c:=make(chan int)
	d:=make(chan int)
	e:=make(chan int)
	q:=make(chan *int,2)
	done:=make(chan int)
	go worker(a,b,c,d,e,q,done)
	if <-done==7 && len(q)==2 {println("ok")}
}`
	for _, tc := range []struct {
		name, early string
		drops       []uint64
	}{
		{"cancel", "", []uint64{3, 4, 2, 1}},
		{"partial", `if len(a)==0{println("ok");return}`, []uint64{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(program, tc.early))
			for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
				if err != nil {
					t.Fatalf("run: %v %q", err, out)
				}
				var got []uint64
				stats, err := readLedger(bytes.NewReader(out), "ok\n", func(g generation, v uint64) {
					got = append(got, g.id)
					switch g.id {
					case 1:
						if g.size%7 != 0 || g.size <= 7*ownershipabi.MailboxBytes {
							t.Fatalf("wrong table size %d", g.size)
						}
					case 2:
						if g.size != 2*ownershipabi.MailboxBytes {
							t.Fatalf("wrong ring size %d", g.size)
						}
					case 3, 4:
						if g.size != 8 || v != g.id+38 {
							t.Fatalf("wrong payload %+v: %d", g, v)
						}
					}
				})
				if err != nil || !slices.Equal(got, tc.drops) || stats.peakObjects != uint64(len(got)) || stats.resizes != 0 {
					t.Fatalf("drops %v stats %+v: %v", got, stats, err)
				}
				t.Logf("drops %v stats %+v", got, stats)
			}
		})
	}
}
