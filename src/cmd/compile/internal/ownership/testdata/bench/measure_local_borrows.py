# Copyright 2026 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

"""Measure compiler cost for 10,000 local borrows and two controls on Linux."""

import argparse
import json
import os
from pathlib import Path
import random
from statistics import median
import tempfile

from measure import execute


def source(kind):
    lines = ["package scale", "func read(p *int) int { return *p }"]
    fault = kind in ("named_fault", "call_fault")
    expression = kind in ("named_expr", "direct_expr")
    if fault or expression:
        lines.append("func step(p *int) int { *p++; return *p }")
    if fault:
        lines.append("func pair(v int, q *int) int { return v + *q }")
    if kind in ("named_order", "call_order"):
        lines.extend(["func step(p *int, fail bool) int { *p++; if fail { panic(1) }; return *p }",
                      "func pair(p,q *int) int { return *p + *q }"])
    if kind in ("fixed_rows", "variable_rows", "two_fields", "one_field"):
        lines.append("func add(p,q *int) int { *p += *q; return *p }")
    for i in range(1000):
        lines.extend([f"func F{i}(x int) int {{", "sum := 0"])
        if fault or expression or kind in ("named_order", "call_order"):
            lines.extend(['defer func() { if recover() != nil { println("stop") } }()', "p := new(x)"])
        for j in range(10):
            if kind in ("split", "interleaved"):
                lo, hi = ("i", "8 + i") if kind == "split" else ("2*i", "2*i + 1")
                lines.extend(["{", "p := new([16]int)", "q := p", "i := x & 7", f"l, h := {lo}, {hi}",
                              f"p[l] = x + {j}", f"q[h] = x - {j}", "sum += p[l] + p[h]", "}"])
                continue
            if kind in ("repeat_mask", "saved_mask"):
                # Hold the accesses constant and vary only the source
                # of the offset used for the second half.
                low = "(x & 7)" if kind == "repeat_mask" else "l"
                lines.extend(["{", "p := new([16]int)", "q := p", "l := x & 7", f"h := 8 + {low}",
                              f"p[l] = x + {j}", f"q[h] = x - {j}", "sum += p[l] + p[h]", "}"])
                continue
            if kind in ("masked_keys", "range_keys"):
                # The mask is redundant for every key the loop can produce.
                key = "(i & 7)" if kind == "masked_keys" else "i"
                lines.extend(["{", "p := new([16]int)", "q := p", "for i := range 8 {",
                              f"p[{key}] = x + {j}", f"q[8 + {key}] = x - {j}",
                              "}", "sum += p[0] + p[15]", "}"])
                continue
            if kind in ("fixed_cells", "bounded_cells"):
                # Both variants compute the same sum. Keep the array and
                # the two pointer copies identical and vary the subscripts.
                lo, hi = ("0", "8") if kind == "fixed_cells" else ("x & 7", "8 + (x & 7)")
                lines.extend(["{", "p := new([16]int)", f"l, h := {lo}, {hi}", "a, b := p, p",
                              f"a[l] = x + {j}", f"b[h] = x - {j}", "sum += p[l] + p[h]", "}"])
                continue
            if kind in ("element_addresses", "array_copies"):
                # Hold the allocation, stores and lifetime of p constant.
                # Only the way we name the two borrowed cells changes.
                a, b = ("&q[1]", "&q[2]") if kind == "element_addresses" else ("q", "q")
                left, right = ("*a", "*b") if kind == "element_addresses" else ("a[1]", "b[2]")
                lines.extend(["{", "p := new([3]int)", "q := p", f"p[0] = x + {j}",
                              f"a := {a}", f"b := {b}", f"{left} = x", f"{right} = x - {j}",
                              "sum += p[0] + p[1] + p[2]", "}"])
                continue
            if expression:
                if kind == "named_expr":
                    lines.extend([f"v{j} := step(p)", f"d{j} := *p", f"sum += 42 / d{j} + v{j}"])
                else:
                    lines.append("sum += 42 / *p + step(p)")
                continue
            if fault:
                # The second argument changes the divisor before Go reads it.
                a, b = "42 / *p", "new(step(p))"
                if kind == "named_fault":
                    lines.extend([f"b{j} := {b}", f"d{j} := *p", f"a{j} := 42 / d{j}"])
                    a, b = f"a{j}", f"b{j}"
                lines.extend([f"v{j} := pair({a}, {b})", f"sum += v{j}"])
                continue
            if kind in ("named_order", "call_order"):
                a, b = "new(*p)", f"new(step(p, x == {j}))"
                if kind == "named_order":
                    lines.extend([f"a{j} := {a}", f"b{j} := {b}"])
                    a, b = f"a{j}", f"b{j}"
                lines.extend([f"v{j} := pair({a}, {b})", f"sum += v{j}"])
                continue
            if kind in ("named_temp", "call_temp"):
                if kind == "named_temp":
                    lines.extend([f"p{j} := new(x + {j})", f"sum += read(p{j})"])
                else:
                    lines.append(f"sum += read(new(x + {j}))")
                continue
            if kind in ("chained_calls", "sibling_calls"):
                root = "q" if kind == "chained_calls" else "p"
                lines.extend([f"p{j} := new(x)", f"q{j} := p{j}", f"r{j} := {root}{j}",
                              f"sum += read(q{j}) + read(r{j})"])
                continue
            if kind in ("separate", "parallel"):
                lines.append(f"v{j} := x + {j}")
                if kind == "parallel":
                    lines.append(f"p{j}, k{j} := &v{j}, x")
                else:
                    lines.extend([f"p{j} := &v{j}", f"k{j} := x"])
                lines.append(f"sum += read(p{j}) + k{j}")
                continue
            if kind == "scalar":
                lines.append(f"sum += x + {j}")
                continue
            if kind in ("fixed_rows", "variable_rows", "two_fields", "one_field"):
                # --rows varies only the two subscripts. --intervals
                # keeps both subscripts and changes the second field.
                first, second = f"i{j}", f"k{j}"
                count, upper, field = 2, "(x>>1)&1", "b"
                if kind == "fixed_rows":
                    first, second = "0", "1"
                elif kind in ("two_fields", "one_field"):
                    count, upper = 4, "2+((x>>1)&1)"
                    if kind == "one_field":
                        field = "a"
                lines.extend([f"var rows{j} [{count}]struct{{a,b int}}", f"i{j},k{j} := x&1,{upper}",
                              f"p{j} := &rows{j}[{first}]", f"q{j} := &rows{j}[{second}]",
                              f"p{j}.a = x+i{j}", f"q{j}.{field} = x+k{j}",
                              f"a{j} := &p{j}.a", f"b{j} := &q{j}.{field}",
                              f"sum += add(a{j}, b{j})"])
                continue
            if kind in ("stable", "reassigned"):
                # Change only the name used in the subscript. Both values
                # are equal when the address is taken.
                index = "k" if kind == "stable" else "i"
                lines.extend([f"v{j} := [2]int{{x, x + {j}}}", f"k{j} := x & 1", f"i{j} := k{j}",
                              f"p{j} := &v{j}[{index}{j}]", f"i{j} = 1 - i{j}",
                              f"sum += read(p{j}) + i{j}"])
                continue
            if kind in ("field", "projection"):
                # Hold the number of declarations, fields and calls constant.
                lines.extend([f"var v{j} struct{{ a,b int }}", f"v{j}.b = x + {j}"])
                if kind == "field":
                    lines.extend([f"p{j} := &v{j}.b", f"q{j} := p{j}"])
                else:
                    lines.extend([f"p{j} := &v{j}", f"q{j} := &p{j}.b"])
                lines.append(f"sum += read(q{j})")
                continue
            lines.append(f"v{j} := x + {j}")
            if kind == "direct":
                lines.append(f"sum += read(&v{j})")
                continue
            lines.append(f"p{j} := &v{j}")
            if kind == "copy":
                lines.extend([f"q{j} := p{j}", f"sum += read(q{j})"])
            else:
                lines.append(f"sum += read(p{j})")
        lines.extend(["return sum", "}"])
    return "\n".join(lines)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("before", type=Path)
    parser.add_argument("after", type=Path)
    parser.add_argument("--samples", type=int, default=15)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--traversal", action="store_true",
                      help="compare both compilers on identical inputs and verify the object files")
    mode.add_argument("--interleaved", action="store_true",
                      help="compare split and interleaved array writes")
    mode.add_argument("--saved-indices", action="store_true",
                      help="compare repeated masks with offsets based on a saved index")
    mode.add_argument("--range-keys", action="store_true",
                      help="compare masked indices with the original range keys")
    mode.add_argument("--array-ranges", action="store_true",
                      help="compare fixed array elements with disjoint ranges of possible indices")
    mode.add_argument("--projection-copies", action="store_true",
                      help="compare element addresses with two copies of a pointer to an array")
    mode.add_argument("--expression-faults", action="store_true",
                      help="compare a compound assignment with explicitly ordered calls and loads")
    mode.add_argument("--argument-faults", action="store_true",
                      help="compare explicit temporaries with a divisor changed by a later call")
    mode.add_argument("--argument-order", action="store_true",
                      help="compare named and direct temporary arguments with a fallible second initializer")
    mode.add_argument("--temporary-calls", action="store_true",
                      help="compare named pointers with fresh allocations passed directly to a call")
    mode.add_argument("--shared-calls", action="store_true",
                      help="compare calls through chained and independent copies of one pointer")
    mode.add_argument("--declarations", action="store_true",
                      help="compare separate and parallel declarations of a local address and a scalar")
    mode.add_argument("--intervals", action="store_true",
                      help="compare borrowing separate fields with using disjoint subscript ranges")
    mode.add_argument("--rows", action="store_true",
                      help="compare separate fields at fixed and variable array indices")
    mode.add_argument("--indices", action="store_true",
                      help="compare a fixed array index with a copy reassigned after address selection")
    mode.add_argument("--projections", action="store_true",
                      help="compare field addresses taken directly and through a pointer")
    mode.add_argument("--copies", action="store_true",
                      help="compare compilers that both support local borrows, adding copies on the newer one")
    args = parser.parse_args()
    if args.samples < 2:
        parser.error("--samples must be at least 2")
    compilers = {"before": args.before.resolve(), "after": args.after.resolve()}
    os.environ["GOMAXPROCS"] = "1"
    with tempfile.TemporaryDirectory() as tmp:
        directory = Path(tmp)
        inputs = {}
        kinds = ["scalar", "direct", "borrow"]
        if args.traversal:
            kinds = ["scalar", "split", "interleaved", "call_fault"]
        elif args.interleaved:
            kinds = ["split", "interleaved"]
        elif args.saved_indices:
            kinds = ["repeat_mask", "saved_mask"]
        elif args.range_keys:
            kinds = ["masked_keys", "range_keys"]
        elif args.array_ranges:
            kinds = ["fixed_cells", "bounded_cells"]
        elif args.projection_copies:
            kinds = ["element_addresses", "array_copies"]
        elif args.expression_faults:
            kinds = ["named_expr", "direct_expr"]
        elif args.argument_faults:
            kinds = ["named_fault", "call_fault"]
        elif args.argument_order:
            kinds = ["named_order", "call_order"]
        elif args.temporary_calls:
            kinds = ["named_temp", "call_temp"]
        elif args.shared_calls:
            kinds = ["chained_calls", "sibling_calls"]
        elif args.declarations:
            kinds = ["separate", "parallel"]
        elif args.intervals:
            kinds = ["two_fields", "one_field"]
        elif args.rows:
            kinds = ["fixed_rows", "variable_rows"]
        elif args.indices:
            kinds = ["stable", "reassigned"]
        elif args.projections:
            kinds = ["field", "projection"]
        elif args.copies:
            kinds.append("copy")
        for kind in kinds:
            inputs[kind] = directory / (kind + ".go")
            inputs[kind].write_text(source(kind))
        # Except for the traversal comparison the last workload
        # requires the new compiler.
        objects = {}
        order = [(rev, kind) for rev in compilers for kind in kinds
                 if args.traversal or (rev, kind) != ("before", kinds[-1])]
        rows = {rev + "_" + kind: [] for rev, kind in order}
        rng = random.Random(27)
        for i in range(args.samples + 1):
            rng.shuffle(order)
            for rev, kind in order:
                wall, rss, cpu = execute([compilers[rev], "-c", "1", "-ownership", "-complete",
                                          "-p", "scale", "-o", directory / "out.a", inputs[kind]])
                if args.traversal:
                    obj = (directory / "out.a").read_bytes()
                    if objects.setdefault(kind, obj) != obj:
                        raise RuntimeError(f"different compiler output for {kind} in round {i}")
                if i:
                    rows[rev + "_" + kind].append({"wall_ms": wall * 1000,
                                                   "cpu_ms": cpu * 1000, "rss_KiB": rss})
    medians = {key: {metric: median(r[metric] for r in samples) for metric in samples[0]}
               for key, samples in rows.items()}
    print(json.dumps({"samples": rows, "medians": medians}, indent=2))


if __name__ == "__main__":
    main()
