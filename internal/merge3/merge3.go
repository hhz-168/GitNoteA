// Package merge3 提供行級三方合併（diff3）實作，供 Pull 自動合併使用。
//
// 設計原則：寧可保守。任何無法確定安全合併的情況都回報 Clean=false，
// 由上層改成「遠端版留原路徑、本地版另存衝突副本」，確保不覆蓋任何一方內容。
package merge3

import (
	"bytes"
	"sort"
	"strings"
)

// Options 控制合併上限，避免超大檔案吃掉記憶體。
type Options struct {
	MaxBytes int // 單一輸入上限，預設 2 MiB
	MaxLines int // 單側行數上限，預設 8000
}

// Result 為三方合併結果。
type Result struct {
	Content   []byte
	Clean     bool
	Conflicts int
}

func (o Options) withDefaults() Options {
	if o.MaxBytes <= 0 {
		o.MaxBytes = 2 << 20
	}
	if o.MaxLines <= 0 {
		o.MaxLines = 8000
	}
	return o
}

// Merge 合併 base / ours / theirs。
func Merge(base, ours, theirs []byte, opts Options) (Result, error) {
	opts = opts.withDefaults()

	if len(base) > opts.MaxBytes || len(ours) > opts.MaxBytes || len(theirs) > opts.MaxBytes {
		return Result{Clean: false}, nil
	}

	// EOL 正規化：Windows CRLF 與遠端 LF 不應造成假衝突。
	b := normalize(base)
	o := normalize(ours)
	t := normalize(theirs)

	if bytes.Equal(o, t) {
		return Result{Content: o, Clean: true}, nil
	}
	if bytes.Equal(b, o) {
		return Result{Content: t, Clean: true}, nil
	}
	if bytes.Equal(b, t) {
		return Result{Content: o, Clean: true}, nil
	}

	if isBinary(b) || isBinary(o) || isBinary(t) {
		return Result{Clean: false}, nil
	}

	baseLines := splitLines(b)
	oursLines := splitLines(o)
	theirsLines := splitLines(t)
	if len(baseLines) > opts.MaxLines || len(oursLines) > opts.MaxLines || len(theirsLines) > opts.MaxLines {
		return Result{Clean: false}, nil
	}

	oursEdits, ok := lineEdits(baseLines, oursLines)
	if !ok {
		return Result{Clean: false}, nil
	}
	theirsEdits, ok := lineEdits(baseLines, theirsLines)
	if !ok {
		return Result{Clean: false}, nil
	}

	merged, conflicts, ok := mergeEdits(baseLines, oursEdits, theirsEdits)
	if !ok {
		return Result{Clean: false}, nil
	}
	return Result{
		Content:   []byte(strings.Join(merged, "")),
		Clean:     conflicts == 0,
		Conflicts: conflicts,
	}, nil
}

func normalize(b []byte) []byte {
	return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
}

func isBinary(b []byte) bool {
	return bytes.IndexByte(b, 0) >= 0
}

// splitLines 依 \n 切分並保留行尾；join 後可還原原文。
func splitLines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	s := string(b)
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i+1])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// edit 表示「把 base[pos:pos+del] 換成 ins」。
type edit struct {
	pos int
	del int
	ins []string
}

const maxDPCells = 16_000_000

// lineEdits 以 LCS 計算 base -> side 的行級編輯。
func lineEdits(base, side []string) ([]edit, bool) {
	n, m := len(base), len(side)
	if n == 0 {
		return []edit{{pos: 0, del: 0, ins: side}}, true
	}
	if m == 0 {
		return []edit{{pos: 0, del: n}}, true
	}
	cells := (n + 1) * (m + 1)
	if cells > maxDPCells {
		return nil, false
	}
	dp := make([]int32, cells)
	at := func(i, j int) int { return i*(m+1) + j }
	for i := 1; i <= n; i++ {
		for j := 1; j <= m; j++ {
			switch {
			case base[i-1] == side[j-1]:
				dp[at(i, j)] = dp[at(i-1, j-1)] + 1
			case dp[at(i-1, j)] >= dp[at(i, j-1)]:
				dp[at(i, j)] = dp[at(i-1, j)]
			default:
				dp[at(i, j)] = dp[at(i, j-1)]
			}
		}
	}

	type op struct {
		kind byte // '=' equal, '-' delete, '+' insert
		line string
	}
	ops := make([]op, 0, n+m)
	i, j := n, m
	for i > 0 || j > 0 {
		switch {
		case i > 0 && j > 0 && base[i-1] == side[j-1]:
			ops = append(ops, op{'=', base[i-1]})
			i--
			j--
		case j > 0 && (i == 0 || dp[at(i, j-1)] >= dp[at(i-1, j)]):
			ops = append(ops, op{'+', side[j-1]})
			j--
		default:
			ops = append(ops, op{'-', base[i-1]})
			i--
		}
	}
	for a, b := 0, len(ops)-1; a < b; a, b = a+1, b-1 {
		ops[a], ops[b] = ops[b], ops[a]
	}

	var edits []edit
	bp := 0
	for k := 0; k < len(ops); {
		if ops[k].kind == '=' {
			bp++
			k++
			continue
		}
		start := bp
		var ins []string
		for k < len(ops) && ops[k].kind != '=' {
			if ops[k].kind == '-' {
				bp++
			} else {
				ins = append(ins, ops[k].line)
			}
			k++
		}
		edits = append(edits, edit{pos: start, del: bp - start, ins: ins})
	}
	return edits, true
}

type sideEdit struct {
	edit
	side int // 0 = ours, 1 = theirs
}

// mergeEdits 將兩側編輯合併。重疊且結果不同時視為衝突（不輸出衝突標記）。
func mergeEdits(base []string, ours, theirs []edit) ([]string, int, bool) {
	all := make([]sideEdit, 0, len(ours)+len(theirs))
	for _, e := range ours {
		all = append(all, sideEdit{edit: e, side: 0})
	}
	for _, e := range theirs {
		all = append(all, sideEdit{edit: e, side: 1})
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].pos != all[j].pos {
			return all[i].pos < all[j].pos
		}
		return all[i].del > all[j].del
	})

	var out []string
	conflicts := 0
	n := len(base)
	pos := 0
	idx := 0
	for pos < n || idx < len(all) {
		if idx >= len(all) {
			out = append(out, base[pos:]...)
			pos = n
			break
		}
		next := all[idx].pos
		if next > pos {
			out = append(out, base[pos:next]...)
			pos = next
		}
		if next < pos {
			// 不應發生：排序保證；保守視為衝突
			return nil, 0, false
		}
		gs := idx
		start := all[idx].pos
		end := start + all[idx].del
		idx++
		for idx < len(all) {
			e := all[idx]
			// 嚴格重疊，或同一個插入點上的多個插入，才視為同一群組。
			// 緊接在替換範圍之後的編輯屬相鄰而非重疊，可安全各自套用。
			if e.pos < end || (e.pos == end && e.del == 0 && end == start) {
				if x := e.pos + e.del; x > end {
					end = x
				}
				idx++
				continue
			}
			break
		}

		var oe, te []edit
		hasO, hasT := false, false
		for k := gs; k < idx; k++ {
			if all[k].side == 0 {
				oe = append(oe, all[k].edit)
				hasO = true
			} else {
				te = append(te, all[k].edit)
				hasT = true
			}
		}
		oVer := buildVersion(base, start, end, oe)
		tVer := buildVersion(base, start, end, te)
		switch {
		case !hasO:
			out = append(out, tVer...)
		case !hasT:
			out = append(out, oVer...)
		case equalLines(oVer, tVer):
			out = append(out, oVer...)
		default:
			conflicts++
		}
		pos = end
	}
	return out, conflicts, true
}

func buildVersion(base []string, start, end int, edits []edit) []string {
	out := make([]string, 0, end-start+8)
	pos := start
	for _, e := range edits {
		if e.pos < start {
			continue
		}
		if e.pos > end {
			break
		}
		if e.pos > pos {
			out = append(out, base[pos:e.pos]...)
		}
		out = append(out, e.ins...)
		if np := e.pos + e.del; np > pos {
			pos = np
		}
	}
	if pos < end {
		out = append(out, base[pos:end]...)
	}
	return out
}

func equalLines(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
