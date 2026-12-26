// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"internal/testenv"
	"io"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Build from inside GOROOT so the same program can import internal/poll
// under both toolchains. Exercise the unmodified package in ordinary mode.
func TestNetpoll(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	overlay := ledgerOverlay(t)
	for _, tc := range []struct {
		name  string
		flags []string
	}{
		{"ordinary", nil}, {"ownership", []string{"-ownership"}}, {"debug", []string{"-ownership", "-gcflags=all=-N -l"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, name := range []string{"workers", "collected", "records", "receipts", "bounded", "relay", "accept", "interrupt", "serial", "disconnect"} {
				t.Run(name, func(t *testing.T) {
					bin := filepath.Join(t.TempDir(), "app")
					args := append([]string{"build", "-buildvcs=false", "-o", bin}, tc.flags...)
					receipts := name == "receipts" || name == "bounded"
					aggregate := receipts || name == "collected" || name == "records"
					trace := aggregate && len(tc.flags) != 0
					if trace {
						args = append(args, overlay)
					}
					if receipts {
						args = append(args, filepath.Join("testdata", "netpoll", "receipt.go"))
					}
					if name == "workers" || aggregate {
						args = append(args, filepath.Join("testdata", "netpoll", "listener.go"))
					}
					args = append(args, filepath.Join("testdata", "netpoll", name+".go"))
					build := testenv.Command(t, testenv.GoToolPath(t), args...)
					build.Env = append(build.Environ(), "GOFLAGS=", "GOWORK=off", "CGO_ENABLED=0", "GOAMD64=v1")
					if out, err := build.CombinedOutput(); err != nil {
						t.Fatalf("build: %v\n%s", err, out)
					}
					ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
					defer cancel()
					switch name {
					case "workers", "collected", "records", "receipts", "bounded":
						testAcceptedTCP(t, ctx, bin, name, trace)
						return
					case "relay":
						testRelay(t, ctx, bin)
						return
					}
					out, err := testenv.CommandContext(t, ctx, bin).CombinedOutput()
					if err != nil || string(out) != "true\n" {
						t.Fatalf("run: %v %q", err, out)
					}
				})
			}
		})
	}
}

// A panic from Accept4 must run the poller's deferred read unlock
// before the caller closes the descriptor. Close waits for the last
// reference, so a missing release prevents the recovery message.
func TestNetpollAcceptUnwind(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	// Preserve the syscall's scheduling point. The listener has no
	// clients, so the real nonblocking call reports EAGAIN.
	const call = "nfd, size, sa, err := accept4(fd, flags)"
	overlay := packageSourceOverlay(t, "syscall", "ownership_linux_amd64.go",
		[2]string{call, call + `; if err == EAGAIN { panic("accept failure") }`})
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		bin := filepath.Join(t.TempDir(), "listener")
		args := append([]string{"build", "-buildvcs=false", "-o", bin, overlay}, flags...)
		args = append(args, "testdata/netpoll/listener.go", "testdata/netpoll/workers.go")
		cmd := testenv.Command(t, testenv.GoToolPath(t), args...)
		cmd.Env = append(cmd.Environ(), "GOFLAGS=", "GOWORK=off", "CGO_ENABLED=0", "GOAMD64=v1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: build: %v\n%s", flags, err, out)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		out, err := testenv.CommandContext(t, ctx, bin).CombinedOutput()
		cancel()
		port, message, ok := strings.Cut(string(out), "\n")
		n, parseErr := strconv.Atoi(port)
		if err != nil || !ok || parseErr != nil || n < 1 || n > 65535 || message != "accept panic\n" {
			t.Fatalf("%v: listener: %v %q", flags, err, out)
		}
	}
}

// Relay traffic between two peers. Both halves of each socket are in use
// at once. Close the write halves only after checking all the replies.
func testRelay(t *testing.T, ctx context.Context, bin string) {
	deadline, _ := ctx.Deadline()
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := l.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	cmd := testenv.CommandContext(t, ctx, bin)
	var clients [2]*net.TCPConn
	for i := range clients {
		c, err := net.DialTCP("tcp4", nil, l.Addr().(*net.TCPAddr))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if err := c.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		clients[i] = c
		peer, err := l.AcceptTCP()
		if err != nil {
			t.Fatal(err)
		}
		f, err := peer.File()
		peer.Close()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		cmd.ExtraFiles = append(cmd.ExtraFiles, f)
	}
	pipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	for _, f := range cmd.ExtraFiles {
		f.Close()
	}
	r := bufio.NewReader(pipe)
	if line, err := r.ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("start: %v %q", err, line)
	}
	var sent [2][]byte
	reply := make([]byte, 4096)
	for round := range 16 {
		for i, c := range clients {
			sent[i] = bytes.Repeat([]byte{byte(i), byte(round)}, len(reply)/2)
			if _, err := c.Write(sent[i]); err != nil {
				t.Fatal(err)
			}
		}
		for i, c := range clients {
			if _, err := io.ReadFull(c, reply); err != nil || !bytes.Equal(reply, sent[1-i]) {
				t.Fatalf("peer %d round %d: reply mismatch, %v", i, round, err)
			}
		}
	}
	for _, c := range clients {
		if err := c.CloseWrite(); err != nil {
			t.Fatal(err)
		}
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil || string(out) != "131072 true true\n" {
		t.Fatalf("relay: %v %q", err, out)
	}
}

// Unlike the relay, the child owns its listener and creates the
// descriptor state inside each concurrently active handler.
func testAcceptedTCP(t *testing.T, ctx context.Context, bin, workload string, trace bool) {
	cmd := testenv.CommandContext(t, ctx, bin)
	pipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	r := bufio.NewReader(pipe)
	var log bytes.Buffer
	if trace {
		// The listener may allocate before printing its port. Keep
		// complete events until the first digit of the port line.
		for {
			tag, err := r.Peek(1)
			if err != nil {
				t.Fatal(err)
			}
			if '0' <= tag[0] && tag[0] <= '9' {
				break
			}
			if _, err := io.CopyN(&log, r, 32); err != nil {
				t.Fatal(err)
			}
		}
	}
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatalf("listener: %v %q", err, line)
	}
	port, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || port < 1 || port > 65535 {
		t.Fatalf("invalid port %q", line)
	}
	addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
	// Drain the pipe while the clients run so that a full ledger
	// cannot block a worker in the middle of a response.
	drained := make(chan error, 1)
	go func() {
		_, err := log.ReadFrom(r)
		drained <- err
	}()
	deadline, _ := ctx.Deadline()
	var clients [8]*net.TCPConn
	for i := range clients {
		c, err := net.DialTCP("tcp4", nil, addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if err := c.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		clients[i] = c
	}
	want := 131072
	if workload == "records" {
		want = exchangeTCPRecords(t, clients)
	} else if workload == "receipts" || workload == "bounded" {
		want = exchangeReceipts(t, clients, workload == "bounded")
	} else {
		exchangeWorkerTCP(t, clients)
	}
	if err := <-drained; err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	marker := strconv.Itoa(want) + "\n"
	if trace {
		stats, err := readLedger(&log, marker, func(generation, uint64) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("socket handlers: %+v", stats)
	} else if log.String() != marker {
		t.Fatalf("completion: %q, want %q", &log, marker)
	}
}

// Split fields across writes and pipeline whole records. EOF in a field
// or between fields of the same record must never publish partial state.
func exchangeTCPRecords(t *testing.T, clients [8]*net.TCPConn) int {
	t.Helper()
	type sample struct{ Sequence, Received, Sent uint32 }
	record := func(i, j int) sample {
		n := uint32(i<<16 | j)
		return sample{n, ^n, n | 1<<31}
	}
	const count = 16
	total := 0
	for i, c := range clients {
		var buf []byte
		for j := range count + 1 {
			r := record(i, j)
			buf = binary.BigEndian.AppendUint32(buf, r.Sequence)
			buf = binary.BigEndian.AppendUint32(buf, r.Received)
			buf = binary.BigEndian.AppendUint32(buf, r.Sent)
		}
		tails := [...]int{0, 1, 3, 4, 5, 8, 10, 11}
		buf = buf[:count*12+tails[i]]
		total += len(buf)
		for _, part := range [][]byte{buf[:1], buf[1:7], buf[7:]} {
			if _, err := c.Write(part); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.CloseWrite(); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range clients {
		dec := json.NewDecoder(c)
		for j := range count {
			var got sample
			if err := dec.Decode(&got); err != nil || got != record(i, j) {
				t.Fatalf("client %d, record %d: got %+v, %v, want %+v", i, j, got, err, record(i, j))
			}
		}
		if err := dec.Decode(new(sample)); err != io.EOF {
			t.Fatalf("client %d: expected EOF, got %v", i, err)
		}
	}
	return total
}

// Split messages at the reader boundary and pipeline the requests.
// The final unterminated line arrives with EOF. Each connection has
// its own byte total, but request numbers must be unique across all
// handlers regardless of scheduling order.
func exchangeReceipts(t *testing.T, clients [8]*net.TCPConn, bounded bool) int {
	t.Helper()
	sizes := []int{1, 255, 256, 257, 512, 4097, 19, 3}
	if bounded {
		sizes = []int{1024, 1024, 1024, 17}
	}
	sizeOf := func(j, client int) int {
		if bounded && j < len(sizes)-1 {
			return sizes[j]
		}
		return sizes[j] + client
	}
	var dec [8]*json.Decoder
	for i, c := range clients {
		dec[i] = json.NewDecoder(c)
		for j := range sizes {
			data := bytes.Repeat([]byte{'a' + byte(i)}, sizeOf(j, i))
			if !bounded && j < len(sizes)-1 {
				data[len(data)-1] = '\n'
			}
			if len(data) > 256 {
				if _, err := c.Write(data[:255]); err != nil {
					t.Fatal(err)
				}
				data = data[255:]
			}
			if _, err := c.Write(data); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.CloseWrite(); err != nil {
			t.Fatal(err)
		}
	}
	seen := make([]bool, len(sizes)*len(clients)+1)
	sum := 0
	for i, d := range dec {
		total := 0
		for j := range sizes {
			size := sizeOf(j, i)
			total += size
			var r struct{ Request, Total, Size int }
			if err := d.Decode(&r); err != nil {
				t.Fatal(i, err)
			}
			if r.Request < 1 || r.Request >= len(seen) || seen[r.Request] || r.Total != total || r.Size != size {
				t.Fatalf("connection %d: unexpected receipt %+v, want total %d, size %d", i, r, total, size)
			}
			seen[r.Request] = true
		}
		if err := d.Decode(new(any)); err != io.EOF {
			t.Fatalf("connection %d: expected EOF, got %v", i, err)
		}
		sum += total
	}
	return sum
}
