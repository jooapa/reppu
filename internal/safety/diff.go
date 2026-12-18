package safety

import (
	"fmt"
	"strings"
)

// OpKind is a line diff operation.
type OpKind byte

// Diff operations.
const (
	OpEqual  OpKind = ' '
	OpDelete OpKind = '-'
	OpInsert OpKind = '+'
)

// Op is one line of an edit script.
type Op struct {
	Kind OpKind
	Line string
	A, B int // 0-based line index in old (A) and new (B)
}

// SplitLines splits text into lines without terminators. A trailing newline
// does not produce an empty last line.
func SplitLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

// maxD bounds the Myers search; beyond it the diff degrades to delete-all +
// insert-all for the differing middle.
const maxD = 4000

// LineDiff computes an edit script from a to b using Myers' algorithm after
// trimming the common prefix and suffix.
func LineDiff(a, b []string) []Op {
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	var ops []Op
	for i := 0; i < pre; i++ {
		ops = append(ops, Op{OpEqual, a[i], i, i})
	}
	ma, mb := a[pre:len(a)-suf], b[pre:len(b)-suf]
	for _, o := range myers(ma, mb) {
		o.A += pre
		o.B += pre
		ops = append(ops, o)
	}
	for i := 0; i < suf; i++ {
		ia, ib := len(a)-suf+i, len(b)-suf+i
		ops = append(ops, Op{OpEqual, a[ia], ia, ib})
	}
	return ops
}

func myers(a, b []string) []Op {
	n, m := len(a), len(b)
	if n == 0 && m == 0 {
		return nil
	}
	fallback := func() []Op {
		var ops []Op
		for i := range a {
			ops = append(ops, Op{OpDelete, a[i], i, 0})
		}
		for j := range b {
			ops = append(ops, Op{OpInsert, b[j], n, j})
		}
		return ops
	}
	if n == 0 || m == 0 {
		return fallback()
	}
	max := n + m
	if max > 2*maxD {
		max = 2 * maxD
	}
	off := max + 1
	v := make([]int, 2*max+3)
	var trace [][]int
	found := false
	for d := 0; d <= max && !found; d++ {
		snap := make([]int, len(v))
		copy(snap, v)
		trace = append(trace, snap)
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[off+k-1] < v[off+k+1]) {
				x = v[off+k+1]
			} else {
				x = v[off+k-1] + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			v[off+k] = x
			if x >= n && y >= m {
				found = true
				break
			}
		}
	}
	if !found {
		return fallback()
	}
	// Backtrack.
	var rev []Op
	x, y := n, m
	for d := len(trace) - 1; d >= 0; d-- {
		vv := trace[d]
		k := x - y
		var pk int
		if k == -d || (k != d && vv[off+k-1] < vv[off+k+1]) {
			pk = k + 1
		} else {
			pk = k - 1
		}
		px := vv[off+pk]
		py := px - pk
		for x > px && y > py {
			x--
			y--
			rev = append(rev, Op{OpEqual, a[x], x, y})
		}
		if d == 0 {
			break
		}
		if x == px {
			y--
			rev = append(rev, Op{OpInsert, b[y], x, y})
		} else {
			x--
			rev = append(rev, Op{OpDelete, a[x], x, y})
		}
	}
	for x > 0 && y > 0 {
		x--
		y--
		rev = append(rev, Op{OpEqual, a[x], x, y})
	}
	ops := make([]Op, len(rev))
	for i := range rev {
		ops[i] = rev[len(rev)-1-i]
	}
	return ops
}

// DiffStat counts inserted and deleted lines.
func DiffStat(ops []Op) (add, del int) {
	for _, o := range ops {
		switch o.Kind {
		case OpInsert:
			add++
		case OpDelete:
			del++
		}
	}
	return
}

// Unified renders ops as a unified diff with ctx context lines. If maxLines
// is positive, output is cut to that many hunk lines.
func Unified(oldName, newName string, ops []Op, ctx, maxLines int) string {
	var sb strings.Builder
	if oldName != "" || newName != "" {
		fmt.Fprintf(&sb, "--- %s\n+++ %s\n", oldName, newName)
	}
	lines := 0
	truncated := false
	i := 0
	for i < len(ops) {
		// find next change
		for i < len(ops) && ops[i].Kind == OpEqual {
			i++
		}
		if i >= len(ops) {
			break
		}
		start := max(0, i-ctx)
		// extend hunk while changes are within 2*ctx
		end := i
		for end < len(ops) {
			if ops[end].Kind != OpEqual {
				end++
				continue
			}
			j := end
			for j < len(ops) && ops[j].Kind == OpEqual {
				j++
			}
			if j < len(ops) && j-end <= 2*ctx {
				end = j
				continue
			}
			end = min(len(ops), end+ctx)
			break
		}
		h := ops[start:end]
		aStart, bStart := h[0].A, h[0].B
		var aLen, bLen int
		for _, o := range h {
			if o.Kind != OpInsert {
				aLen++
			}
			if o.Kind != OpDelete {
				bLen++
			}
		}
		fmt.Fprintf(&sb, "@@ -%d,%d +%d,%d @@\n", aStart+1, aLen, bStart+1, bLen)
		for _, o := range h {
			if maxLines > 0 && lines >= maxLines {
				truncated = true
				break
			}
			sb.WriteByte(byte(o.Kind))
			sb.WriteString(o.Line)
			sb.WriteByte('\n')
			lines++
		}
		if truncated {
			break
		}
		i = end
	}
	if truncated {
		sb.WriteString("… (diff truncated)\n")
	}
	return sb.String()
}
