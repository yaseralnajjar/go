// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

// The checked source avoids dependencies on internal buffers, reflection
// and synchronization. Keep the exposed interfaces, constants and error
// initializers identical to those of the ordinary library.
func TestErrorAPI(t *testing.T) {
	for _, tc := range []struct {
		pkg      string
		ordinary []string
	}{
		{"io", []string{"io.go", "pipe.go"}},
		{"strconv", []string{"number.go"}},
	} {
		t.Run(tc.pkg, func(t *testing.T) {
			declarations := func(files ...string) map[string]string {
				decls := make(map[string]string)
				for _, name := range files {
					fs := token.NewFileSet()
					path := filepath.Join(testenv.GOROOT(t), "src", tc.pkg, name)
					file, err := parser.ParseFile(fs, path, nil, parser.SkipObjectResolution)
					if err != nil {
						t.Fatal(err)
					}
					for _, decl := range file.Decls {
						d, ok := decl.(*ast.GenDecl)
						if !ok {
							continue
						}
						for _, spec := range d.Specs {
							var id *ast.Ident
							switch s := spec.(type) {
							case *ast.TypeSpec:
								if _, ok := s.Type.(*ast.InterfaceType); !ok {
									continue
								}
								id = s.Name
							case *ast.ValueSpec:
								id = s.Names[0]
								if id.Name != "EOF" && !strings.HasPrefix(id.Name, "Err") && !strings.HasPrefix(id.Name, "Seek") {
									continue
								}
							default:
								continue
							}
							if !id.IsExported() {
								continue
							}
							var buf strings.Builder
							if err := format.Node(&buf, fs, spec); err != nil {
								t.Fatal(err)
							}
							decls[id.Name] = d.Tok.String() + " " + buf.String()
						}
					}
				}
				return decls
			}
			want := declarations(tc.ordinary...)
			got := declarations("ownership.go")
			if len(want) == 0 {
				t.Fatal("no ordinary declarations")
			}
			for name, decl := range want {
				if got[name] != decl {
					t.Errorf("%s: got %q, want %q", name, got[name], decl)
				}
				delete(got, name)
			}
			if len(got) != 0 {
				t.Errorf("extra checked declarations: %v", got)
			}
		})
	}
}

// Compare complete declarations so changes to error handling in the
// ordinary library cannot leave a stale checked implementation.
func TestReaderBodies(t *testing.T) {
	read := func(name string) map[string]string {
		fs := token.NewFileSet()
		path := filepath.Join(testenv.GOROOT(t), "src", "io", name)
		file, err := parser.ParseFile(fs, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		decls := make(map[string]string)
		for _, d := range file.Decls {
			f, ok := d.(*ast.FuncDecl)
			if !ok || f.Recv != nil {
				continue
			}
			var buf strings.Builder
			if err := format.Node(&buf, fs, f); err != nil {
				t.Fatal(err)
			}
			decls[f.Name.Name] = buf.String()
		}
		return decls
	}
	want, got := read("io.go"), read("ownership.go")
	for _, name := range []string{"ReadFull", "ReadAtLeast"} {
		if want[name] == "" || want[name] != got[name] {
			t.Errorf("checked %s differs from io.go", name)
		}
	}
}
