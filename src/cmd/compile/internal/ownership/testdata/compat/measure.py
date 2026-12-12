# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

"""Build and run representative dependency APIs with the fork and official Go."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile


# Every program prints "ok" only after checking the value returned by the API.
cases = {
    "cmp.Or": ("cmp", "", "cmp.Or(0, 4) == 4"),
    "cmp.Compare and Less": ("cmp", "", "cmp.Compare(9, 4) == 1 && cmp.Less(-3, 4)"),
    "slices.Contains": ("slices", "", "slices.Contains([]int{4, 0, 9}, 9)"),
    "bits.OnesCount64": ("math/bits", "", "bits.OnesCount64(0x8000000000000003) == 3"),
    "binary.BigEndian": ("encoding/binary", "", "binary.BigEndian.Uint32([]byte{0, 0, 1, 2}) == 258"),
    "strings.Index": ("strings", "", 'strings.Index("ownership", "ship") == 5'),
    "sync.Mutex": ("sync", "func run() int {var m sync.Mutex; m.Lock(); x:=5; m.Unlock(); return x}", "run() == 5"),
    "list.Len": ("container/list", "", "new(list.List).Len() == 0"),
    "ring.Len": ("container/ring", "func length() int {var r ring.Ring; return r.Len()}", "length() == 1"),
    "color.Gray.RGBA": (
        "image/color",
        """func grayOK() bool {
            r, g, b, a := (color.Gray{Y: 17}).RGBA()
            return r == 0x1111 && g == r && b == r && a == 0xffff
        }""",
        "grayOK()",
    ),
    "unicode.IsDigit": ("unicode", "", "unicode.IsDigit('7') && !unicode.IsDigit('x')"),
    "utf16.IsSurrogate": ("unicode/utf16", "", "utf16.IsSurrogate(0xd801) && !utf16.IsSurrogate(127)"),
    "utf8.ValidRune": ("unicode/utf8", "", "utf8.ValidRune(0x1f336) && !utf8.ValidRune(0xd800)"),
    "constraints.Integer": (
        "golang.org/x/exp/constraints",
        "func maxValue[T constraints.Integer](a, b T) T {if a>b {return a};return b}",
        "maxValue(uint64(41), uint64(7)) == 41 && maxValue(-3, -8) == -3",
    ),
    "xxhash.Sum64": ("github.com/cespare/xxhash/v2", "", "xxhash.Sum64(nil) == 0xef46db3751d8e999"),
    "uuid.MustParse": (
        "github.com/google/uuid", "",
        'uuid.MustParse("6ba7b810-9dad-11d1-80b4-00c04fd430c8") == uuid.NameSpaceDNS',
    ),
}


def check(go, source, app, env, ownership=False):
    flags = ["-ownership"] if ownership else []
    result = subprocess.run(
        [go, "build", "-mod=readonly", "-buildvcs=false", "-trimpath", "-ldflags=-buildid=",
         *flags, "-o", app, source],
        cwd=source.parent, env=env, capture_output=True, text=True,
    )
    if result.returncode:
        diagnostics = sorted({line.split("ownership: ", 1)[1] for line in result.stderr.splitlines()
                              if "ownership: " in line})
        if ownership and diagnostics and "internal compiler error" not in result.stderr:
            return {"status": "rejected", "diagnostics": diagnostics}
        raise RuntimeError(result.stderr)
    run = subprocess.run([app], env=env, capture_output=True, timeout=30, check=True)
    if run.stdout or run.stderr != b"ok\n":
        raise RuntimeError(f"{app.name} produced {run.stdout!r} on stdout and {run.stderr!r} on stderr")
    evidence = {"status": "passed", "sha256": hashlib.sha256(app.read_bytes()).hexdigest()}
    if ownership:
        nm = subprocess.check_output([go, "tool", "nm", app], env=env, text=True)
        symbols = {line.split()[-1] for line in nm.splitlines() if line.split()}
        gc = symbols.intersection({"runtime.gcStart", "runtime.mallocgc", "runtime.gcBgMarkWorker"})
        entry = sorted(sym for sym in symbols if sym.startswith("_rt0_amd64_linux_ownership"))
        if gc or len(entry) != 1:
            raise RuntimeError(f"unexpected runtime symbols in {source}: GC={sorted(gc)}, entry={entry}")
        evidence["startup_symbol"] = entry[0]
    return evidence


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("fork", type=Path)
    parser.add_argument("official", type=Path)
    args = parser.parse_args()
    fork, official = args.fork.resolve(), args.official.resolve()
    env = dict(os.environ, GOFLAGS="", GOWORK="off", GOOS="linux", GOARCH="amd64", GOAMD64="v1", CGO_ENABLED="0")
    here = Path(__file__).resolve().parent
    report = {}
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        for name in ("go.mod", "go.sum"):
            (root / name).write_bytes((here / name).read_bytes())
        source, app = root / "main.go", root / "app"
        for name, (package, declarations, predicate) in cases.items():
            source.write_text(f'package main\nimport "{package}"\n{declarations}\n'
                              f'func main() {{if {predicate} {{println("ok")}}}}\n')
            stock = check(official, source, app, env)
            ordinary = check(fork, source, app, env)
            report[name] = {"ordinary_matches_official": ordinary == stock,
                            "ownership": check(fork, source, app, env, ownership=True)}
    print(json.dumps(report, indent=2))
    mismatches = [name for name, row in report.items() if not row["ordinary_matches_official"]]
    if mismatches:
        raise SystemExit("ordinary executables differ from official Go for " + ", ".join(mismatches))


if __name__ == "__main__":
    main()
