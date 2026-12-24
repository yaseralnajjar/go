// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"strings"
	"testing"
)

// Run the public APIs through a package boundary. Include payloads a
// numerical conversion would destroy, especially negative zero and NaNs.
func TestFloatRepresentation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "codec/bits.go", `package codec
import ("encoding/binary"; "math")
func Decode(p []byte) float64 {
 _ = p[7]
 return math.Float64frombits(binary.BigEndian.Uint64(p))
}
func Check(b uint64) bool {
 var frame [8]byte
 binary.BigEndian.PutUint64(frame[:], b)
 return math.Float64bits(Decode(frame[:]))==b &&
  math.Float32bits(math.Float32frombits(uint32(b)))==uint32(b)
}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/codec"; "math")
func main(){
 if !codec.Check(0) || !codec.Check(1) || !codec.Check(1<<63) ||
  !codec.Check(0x7ff000007f800000) || !codec.Check(0xfff00000ff800000) ||
  !codec.Check(0x7ff800007fc01234) || !codec.Check(0xfff012347f800123) ||
  !codec.Check(0x7fefffff7f7fffff) || !codec.Check(1<<31) {return}
 x:=uint64(7)
 for i:=0;i<4096;i++{
  x=x*6364136223846793005+1
  if !codec.Check(x){return}
 }
 z:=math.Copysign(0,-1)
 if math.Signbit(math.Min(z,0)) && !math.Signbit(math.Max(z,0)) &&
  math.IsInf(math.Inf(-1),-1) && math.IsNaN(math.NaN()) && math.Nextafter(0,1)==math.SmallestNonzeroFloat64 &&
  math.RoundToEven(-2.5)==-2 && math.Sqrt(9)==3 && math.Hypot(3,4)==5 && math.FMA(3,4,-1)==11 &&
  math.Pow10(-32)==1e-32 && math.Pow10(-324)==0 && math.IsInf(math.Pow10(309),1) {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestFloatOperationSignature(t *testing.T) {
	dir := setup(t)
	run, _ := archiveCommands(t, dir)
	for _, decl := range []string{
		"func Float32bits(f float64) uint32",
		"func Float64bits(f *float64) uint64",
		"func Float32frombits(b uint32) float64",
		"func Float64frombits(b uint64) *float64",
		"func Float64bits(f ...float64) uint64",
		"func Float64bits(_ float64) uint64",
	} {
		write(t, dir, "math.go", "package math\n//go:noescape\n"+decl+"\n")
		out, err := run(testenv.GoToolPath(t), "tool", "compile", "-complete", "-ownership", "-std", "-p", "math", "math.go")
		if err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
			t.Fatalf("%s: %v\n%s", decl, err, out)
		}
	}
}
