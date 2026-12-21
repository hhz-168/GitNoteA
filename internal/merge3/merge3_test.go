package merge3

import (
	"strings"
	"testing"
)

func mustMerge(t *testing.T, base, ours, theirs string) Result {
	t.Helper()
	res, err := Merge([]byte(base), []byte(ours), []byte(theirs), Options{})
	if err != nil {
		t.Fatalf("Merge returned error: %v", err)
	}
	return res
}

func TestMergeTable(t *testing.T) {
	cases := []struct {
		name      string
		base      string
		ours      string
		theirs    string
		clean     bool
		want      string // clean 時比對完整內容
		contains  []string
		notExists []string
	}{
		{
			name: "all same", base: "a\nb\n", ours: "a\nb\n", theirs: "a\nb\n",
			clean: true, want: "a\nb\n",
		},
		{
			name: "only ours changed", base: "a\nb\n", ours: "a\nB\n", theirs: "a\nb\n",
			clean: true, want: "a\nB\n",
		},
		{
			name: "only theirs changed", base: "a\nb\n", ours: "a\nb\n", theirs: "a\nB\n",
			clean: true, want: "a\nB\n",
		},
		{
			name: "both changed to same", base: "a\nb\nc\n", ours: "a\nX\nc\n", theirs: "a\nX\nc\n",
			clean: true, want: "a\nX\nc\n",
		},
		{
			name: "non-overlapping different lines", base: "1\n2\n3\n4\n5\n", ours: "1\nTWO\n3\n4\n5\n", theirs: "1\n2\n3\n4\nFIVE\n",
			clean: true, want: "1\nTWO\n3\n4\nFIVE\n",
		},
		{
			name: "ours prepend theirs append", base: "middle\n", ours: "top\nmiddle\n", theirs: "middle\nbottom\n",
			clean: true, want: "top\nmiddle\nbottom\n",
		},
		{
			name: "same line conflict", base: "a\nb\n", ours: "a\nOURS\n", theirs: "a\nTHEIRS\n",
			clean: false,
		},
		{
			name: "line deletion vs edit conflict", base: "a\nb\nc\n", ours: "a\nc\n", theirs: "a\nB\nc\n",
			clean: false,
		},
		{
			name: "ours deletes everything", base: "a\nb\n", ours: "", theirs: "A\nb\n",
			clean: false,
		},
		{
			name: "crlf vs lf only", base: "a\r\nb\r\n", ours: "a\r\nb\r\n", theirs: "a\nb\n",
			clean: true, want: "a\nb\n",
		},
		{
			name: "crlf ours edit vs lf theirs edit different lines", base: "1\n2\n3\n", ours: "1\r\nTWO\r\n3\r\n", theirs: "1\n2\nTHREE\n",
			clean: true, want: "1\nTWO\nTHREE\n",
		},
		{
			name: "empty base both add different", base: "", ours: "ours\n", theirs: "theirs\n",
			clean: false,
		},
		{
			name: "empty base ours adds", base: "", ours: "ours\n", theirs: "",
			clean: true, want: "ours\n",
		},
		{
			name: "no trailing newline preserved", base: "a\nb", ours: "a\nB", theirs: "a\nb",
			clean: true, want: "a\nB",
		},
		{
			name: "multi hunk both sides", base: "1\n2\n3\n4\n5\n6\n7\n", ours: "one\n2\n3\n4\n5\n6\n7\n", theirs: "1\n2\n3\n4\n5\n6\nseven\n",
			clean: true, want: "one\n2\n3\n4\n5\n6\nseven\n",
		},
		{
			name: "theirs inserts before ours edits next line", base: "a\nb\n", ours: "a\nB\n", theirs: "a\ninserted\nb\n",
			clean: false,
		},
		{
			name: "both insert different at start", base: "a\n", ours: "X\na\n", theirs: "Y\na\n",
			clean: false,
		},
		{
			name: "both insert same at start", base: "a\n", ours: "X\na\n", theirs: "X\na\n",
			clean: true, want: "X\na\n",
		},
		{
			name: "ours deletes line theirs edits other line", base: "1\n2\n3\n", ours: "1\n3\n", theirs: "1\n2\nTHREE\n",
			clean: true, want: "1\nTHREE\n",
		},
		{
			name: "both delete same line", base: "a\nb\nc\n", ours: "a\nc\n", theirs: "a\nc\n",
			clean: true, want: "a\nc\n",
		},
		{
			name: "crlf both sides edit different lines", base: "1\n2\n3\n4\n", ours: "1\r\nTWO\r\n3\r\n4\r\n", theirs: "1\n2\n3\nFOUR\n",
			clean: true, want: "1\nTWO\n3\nFOUR\n",
		},
		{
			name: "crlf no trailing newline", base: "a\r\nb", ours: "a\r\nB", theirs: "a\nb",
			clean: true, want: "a\nB",
		},
		{
			name: "chinese lines different sections", base: "第一行\n第二行\n第三行\n第四行\n", ours: "第一行\n第二行改\n第三行\n第四行\n", theirs: "第一行\n第二行\n第三行\n第四行改\n",
			clean: true, want: "第一行\n第二行改\n第三行\n第四行改\n",
		},
		{
			name: "blank line append vs edit", base: "a\n\nc\n", ours: "a\n\nc\nours\n", theirs: "a\n\nC\n",
			clean: true, want: "a\n\nC\nours\n",
		},
		{
			name: "ours appends theirs earlier edit", base: "1\n2\n", ours: "1\n2\n3\n", theirs: "1\nTWO\n",
			clean: true, want: "1\nTWO\n3\n",
		},
		{
			name: "both same insert at eof", base: "a\n", ours: "a\nX\n", theirs: "a\nX\n",
			clean: true, want: "a\nX\n",
		},
		{
			name: "ours edits single line theirs deletes it", base: "only\n", ours: "ONLY\n", theirs: "",
			clean: false,
		},
		{
			name: "trailing space vs two spaces", base: "a\nb\n", ours: "a\nb \n", theirs: "a\nb  \n",
			clean: false,
		},
		{
			name: "tab vs space same line", base: "a\nb\n", ours: "a\n\tb\n", theirs: "a\n b\n",
			clean: false,
		},
		{
			name: "ours edits lines 1 and 3 theirs line 2", base: "1\n2\n3\n", ours: "O1\n2\nO3\n", theirs: "1\nT2\n3\n",
			clean: true, want: "O1\nT2\nO3\n",
		},
		{
			name: "ours deletes first theirs edits last", base: "a\nb\nc\n", ours: "b\nc\n", theirs: "a\nb\nC\n",
			clean: true, want: "b\nC\n",
		},
		{
			name: "theirs inserts mid ours appends", base: "a\nc\n", ours: "a\nc\nE\n", theirs: "a\nb\nc\n",
			clean: true, want: "a\nb\nc\nE\n",
		},
		{
			name: "both insert different mid", base: "a\nb\n", ours: "a\nX\nb\n", theirs: "a\nY\nb\n",
			clean: false,
		},
		{
			name: "ours deletes all theirs appends", base: "a\n", ours: "", theirs: "a\nX\n",
			clean: true, want: "X\n",
		},
		{
			name: "both delete different lines", base: "1\n2\n3\n4\n", ours: "1\n3\n4\n", theirs: "1\n2\n4\n",
			clean: true, want: "1\n4\n",
		},
		{
			name: "ours edits first theirs appends eof", base: "a\nb\nc\n", ours: "A\nb\nc\n", theirs: "a\nb\nc\nX\n",
			clean: true, want: "A\nb\nc\nX\n",
		},
		{
			name: "ours inserts after first theirs edits first", base: "a\nb\n", ours: "a\nX\nb\n", theirs: "A\nb\n",
			clean: true, want: "A\nX\nb\n",
		},
		{
			name: "both replace same range same content", base: "a\nb\nc\n", ours: "a\nX\nZ\n", theirs: "a\nX\nZ\n",
			clean: true, want: "a\nX\nZ\n",
		},
		{
			name: "delete last line vs edit last line", base: "a\nb\nc\n", ours: "a\nb\n", theirs: "a\nb\nC\n",
			clean: false,
		},
		{
			name: "ours replaces line with two theirs edits other", base: "a\nb\nc\n", ours: "a\nX1\nX2\nc\n", theirs: "a\nb\nC\n",
			clean: true, want: "a\nX1\nX2\nC\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := mustMerge(t, tc.base, tc.ours, tc.theirs)
			if res.Clean != tc.clean {
				t.Fatalf("Clean=%v, want %v; content=%q", res.Clean, tc.clean, res.Content)
			}
			if tc.clean && string(res.Content) != tc.want {
				t.Fatalf("content=%q, want %q", res.Content, tc.want)
			}
			if strings.Contains(string(res.Content), "<<<<<<<") || strings.Contains(string(res.Content), ">>>>>>>") {
				t.Fatalf("result must not contain conflict markers: %q", res.Content)
			}
		})
	}
}

func TestMergeBinaryIsNotClean(t *testing.T) {
	base := []byte{0x00, 0x01, 0x02}
	ours := []byte{0x00, 0x01, 0x03}
	theirs := []byte{0x00, 0x01, 0x04}
	res, err := Merge(base, ours, theirs, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Clean {
		t.Fatal("binary content must not be auto-merged")
	}
}

func TestMergeTooLargeIsNotClean(t *testing.T) {
	big := make([]byte, 1024)
	for i := range big {
		big[i] = 'a'
	}
	res, err := Merge(big, append(big, 'x'), append(big, 'y'), Options{MaxBytes: 16})
	if err != nil {
		t.Fatal(err)
	}
	if res.Clean {
		t.Fatal("oversized input must not be auto-merged")
	}
}
