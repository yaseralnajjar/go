// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Use a custom argv[0] to detect confusing the executable path with the
// first argument. Include embedded newlines, arbitrary bytes and a string
// crossing several pages. Compare lengths as well as the raw bytes.
func TestProcessArgs(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "os"
func init(){println(len(os.Args),cap(os.Args))}
func main(){for i,s:=range os.Args{println(i,len(s),s)}}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		for _, words := range [][]string{{"cli"}, {""}, {"different", "", "two words", "λ\n\xff", strings.Repeat("x", 16385)}, strings.Fields(strings.Repeat("a b c ", 512))} {
			var want strings.Builder
			fmt.Fprintln(&want, len(words), cap(append([]string{}, words...)))
			for i, s := range words {
				fmt.Fprintln(&want, i, len(s), s)
			}
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Args = words
			out, err := cmd.CombinedOutput()
			if err != nil || string(out) != want.String() {
				t.Fatalf("%v argc=%d: %v, got %d bytes %.80q, want %d bytes %.80q", flags, len(words), err, len(out), out, want.Len(), want.String())
			}
		}
	}
}

func TestProcessArgsAcrossStacks(t *testing.T) {
	stack := strings.Replace(ownedStackFixture(4, 256), "package main", "package main\nimport \"os\"", 1)
	for _, tc := range []struct{ name, source string }{
		{"stack", strings.Replace(stack, `println("pass")`, `if len(os.Args)>1 && os.Args[1]=="abc"{println("pass")}`, 1)},
		{"worker", `package main
import "os"
func read(c chan int){n:=0;for _,s:=range os.Args{n+=len(s)};c<-n}
func main(){c:=make(chan int);go read(c);if <-c==6{println("pass")}}`},
		{"launcher", `package main
import "os"
func work(c chan int){c<-len(os.Args)}
func run()int{
	c:=make(chan int)
	go work(c)
	if len(os.Args)<2{return 0}
	return <-c
}
func main(){if run()==2&&len(os.Args)>1&&os.Args[1]=="abc"{println("pass")}}`},
		{"import", `package main
import "example.org/check/leaf"
func main(){if leaf.At(1)=="abc" && leaf.At(2)==""{println("pass")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
import "os"
func At(i int) string { if i>=0&&i<len(os.Args){return os.Args[i]};return "" }`)
			write(t, dir, "main.go", tc.source)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v\n%s", flags, err, out)
				}
				cmd := testenv.Command(t, filepath.Join(dir, "app"), "abc")
				cmd.Args[0] = "cli"
				if out, err := cmd.CombinedOutput(); err != nil || string(out) != "pass\n" {
					t.Fatalf("%v: %v %q", flags, err, out)
				}
			}
		})
	}
}

func TestProcessArgsReject(t *testing.T) {
	for _, body := range []string{
		`os.Args=nil`, `os.Args[0]="bad"`, `clear(os.Args)`, `_=&os.Args[0]`, `a:=os.Args;a[0]="bad"`,
		`os.Args=append(os.Args,"bad")`, `_ = copy(os.Args,[]string{"bad"})`, `go func(){os.Args[0]="bad"}()`,
		`println(os.Args[len(os.Args)])`,
	} {
		t.Run(body, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"os\"\nfunc main(){"+body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestProcessArgsMapping(t *testing.T) {
	dir := setup(t)
	testenv.MustHaveExecPath(t, "strace")
	trace := filepath.Join(dir, "trace")
	if out, err := testenv.Command(t, "strace", "-qq", "-e", "inject=mmap:error=ENOMEM:when=100", "-o", trace, "true").CombinedOutput(); err != nil {
		t.Skipf("requires strace fault injection: %v\n%s", err, out)
	}
	write(t, dir, "main.go", `package main
import "os"
func main(){println(len(os.Args))}`)
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, fault := range []string{"none", "mmap", "munmap"} {
		args := []string{"-qq", "-e", "trace=mmap,munmap", "-o", trace}
		if fault != "none" {
			args = append(args, "-e", "inject="+fault+":error=ENOMEM")
		}
		out, err := testenv.Command(t, "strace", append(args, filepath.Join(dir, "app"), "", "xyz")...).CombinedOutput()
		if fault == "none" {
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) != 2 || !strings.HasPrefix(lines[0], "mmap(NULL, 48, ") {
				t.Fatalf("mapping: %s", data)
			}
			_, addr, ok := strings.Cut(lines[0], "= ")
			if !ok || !strings.HasPrefix(addr, "0x") || !strings.HasPrefix(lines[1], "munmap("+addr+", 48)") || !strings.HasSuffix(lines[1], "= 0") {
				t.Fatalf("release: %s", data)
			}
		} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 {
			t.Fatalf("%s: want fatal exit, got %v", fault, err)
		}
		want := "3\n"
		if fault == "mmap" {
			want = ""
		}
		if string(out) != want {
			t.Fatalf("%s: got %q, want %q", fault, out, want)
		}
	}
}

func TestProcessArgsContract(t *testing.T) {
	const main = "CALL main·main<ABIInternal>(SB)"
	const release = "CALL runtime·ownershipReleaseArgs<ABIInternal>(SB)"
	const sequence = main + "\n#ifdef GOOWNERSHIP_OS\n\t" + release + "\n#endif"
	const entry = "ownership_linux_amd64.s"
	const decl = "ownership_linux_amd64.go"
	for _, tc := range []struct{ name, pkg, file, old, new, want string }{
		{"wrong type", "os", decl, "var Args []string", "var Args []byte", "os.Args must be an uninitialized []string"},
		{"initializer", "os", decl, "var Args []string", `var Args = []string{"fake"}`, "os.Args must be an uninitialized []string"},
		{"early", "runtime", entry, sequence, release + "\n\t" + main, "invalid argument lifetime transition"},
		{"missing", "runtime", entry, sequence, main, "incomplete argument lifetime"},
		{"duplicate", "runtime", entry, sequence, sequence + "\n\t" + release, "invalid argument lifetime transition"},
		{"address", "runtime", entry, sequence, "LEAQ runtime·ownershipArgTarget(SB), BX\n\t" + sequence, "references private argument storage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "os"
func main(){println(len(os.Args))}`)
			overlay := packageSourceOverlay(t, tc.pkg, tc.file, [2]string{tc.old, tc.new})
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership:") || !strings.Contains(out, tc.want) || strings.Contains(out, "panic:") {
				t.Fatalf("want %q, got %v\n%s", tc.want, err, out)
			}
		})
	}
}

// Startup publishes the process table separately from ordinary package
// variables. A read of the table cannot vouch for any other storage.
func TestProcessPublishedValues(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
var Value = 41
func Change(){Value++}
`)
	const program = `package main
import ("example.org/check/leaf";"os";"syscall")
func worker(c chan int){
	if len(os.Args)==0 {c<-0;return}
	c<-leaf.Value+syscall.Stdout
}
func main(){
	c:=make(chan int)
	go worker(c)
	println(<-c)
}`
	write(t, dir, "main.go", program)
	checkProfiles(t, dir, "42\n")
	write(t, dir, "main.go", strings.Replace(program, "go worker(c)", "leaf.Change();go worker(c)", 1))
	rejectProfilesWith(t, dir, "worker reaches package state")
}
