// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package load

import (
	"strings"
	"testing"
)

const writerAPI = `
type Sink interface{Write()}
type Encoder struct{out Sink}
func New(out Sink)*Encoder{return &Encoder{out:out}}
func (e *Encoder)Encode(v any){write(e.out,v)}
func write(out Sink, v any){out.Write()}
func Send(s Sink){s.Write()}
var shared Encoder
func Shared(out Sink)*Encoder{return &shared}
func Global(out Sink)*Encoder{return &Encoder{out:shared.out}}
func Delayed(out Sink)*Encoder{defer func(){shared.out=out}();return &Encoder{out}}
`

func TestOwnershipArgumentSources(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		broad      bool
	}{
		{"local", "api.Send(file(1))", false},
		{"copy", "a:=file(1); b:=a; api.Send(b)", false},
		{"address", "a:=file(1); api.Send(&a)", false},
		{"immediate", "api.New(file(1)).Encode(42)", false},
		{"local result", "enc:=api.New(file(1)); enc.Encode(42)", false},
		{"record", "var t totals;api.New(file(1)).Encode(t)", false},
		{"builtin result", "n:=peer.Number();api.New(file(1)).Encode(n)", false},
		{"external result", "n:=peer.Value();api.New(file(1)).Encode(n)", true},
		{"external writer", "api.New(peer.Output).Encode(42)", true},
		{"union", "api.New(file(1)).Encode(1);api.New(peer.Output).Encode(2)", true},
		{"unknown first", "var w api.Sink=peer.Output;api.Send(w);api.Send(file(1))", true},
		{"alias", "api.Send(alias(1))", true},
		{"embedded", "api.Send(wrapper{peer.Output})", true},
		{"hidden", "var t dynamic;api.New(file(1)).Encode(t)", true},
		{"shadow", "file:=func(i int)peer.S{return peer.Output};api.Send(file(1))", true},
		{"shared", "api.Shared(file(1)).Encode(42)", true},
		{"global", "api.Global(file(1)).Encode(42)", true},
		{"deferred", "api.Delayed(file(1)).Encode(42)", true},
		{"escape", "e:=api.New(file(1));_ = e;e.Encode(42)", true},
		{"method value", "encode:=api.New(file(1)).Encode;encode(42)", true},
		{"different constructors", "api.New(file(1)).Encode(1);api.Shared(file(1)).Encode(2)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := ownershipTestFile(t)
			api := file("api", writerAPI)
			peer := file("peer", `
type S int
var Output S
func(S)Write(){}
func Number()uint64{return 1}
func Value()S{return Output}
`)
			app := file("main", `import("api";"peer")
type file int
func(file)Write(){}
type alias = peer.S
type wrapper struct{peer.S}
type count uint64
type totals struct{N [2]count}
type dynamic struct{Value any}
func main(){_ = peer.Number();`+tc.body+"}", api, peer)
			ownershipRoots([]*Package{app}, map[*Package]bool{app: true, api: true, peer: true})
			got := peer.Internal.OwnershipRoots
			if !strings.Contains(got, "Number") || strings.Contains(got, ".Write") != tc.broad {
				t.Fatalf("peer roots %q, want broad dispatch %v", got, tc.broad)
			}
		})
	}
}

func TestOwnershipLocalArgumentMethod(t *testing.T) {
	file := ownershipTestFile(t)
	api := file("api", writerAPI)
	leaf := file("leaf", "func Needed(){};func Other(){}")
	bridge := file("bridge", `import("api";"leaf")
type output int
func(output)Write(){leaf.Needed()}
type spare int
func(spare)Write(){leaf.Other()}
func Run(){api.New(output(1)).Encode(42)}
`, api, leaf)
	app := file("main", `import "bridge";func main(){bridge.Run()}`, bridge)
	ownershipRoots([]*Package{app}, map[*Package]bool{app: true, bridge: true, api: true, leaf: true})
	if got := leaf.Internal.OwnershipRoots; got != "ownershiproots Needed\n" {
		t.Fatalf("leaf roots %q, want only the invoked local method's dependency", got)
	}
}

func TestOwnershipShadowedScalar(t *testing.T) {
	file := ownershipTestFile(t)
	api := file("api", writerAPI)
	peer := file("peer", "type T int;func(T)Write(){}")
	other := file("other", `import "peer";type uint64 = peer.T;func Number()uint64{return 1}`, peer)
	app := file("main", `import("api";"other";"peer")
type file int
func(file)Write(){}
func main(){_ = peer.T(1);api.New(file(1)).Encode(other.Number())}`, api, other, peer)
	ownershipRoots([]*Package{app}, map[*Package]bool{app: true, other: true, api: true, peer: true})
	if got := peer.Internal.OwnershipRoots; !strings.Contains(got, ".Write") {
		t.Fatalf("lost method on an alias of a shadowed scalar in %q", got)
	}
}
