package importutil

import "testing"

func TestManagedAssetName(t *testing.T) {
	cases := map[string]string{
		"螢幕截圖 2026 (1).png":    "螢幕截圖_2026_1.png",
		"report [final]#2.PDF": "report_final_2.pdf",
		"100% done.txt":        "100_done.txt",
		"  .png":               "asset.png",
		"no-ext":               "no-ext",
		"x.<y>":                "x._y",
	}
	for in, want := range cases {
		if got := ManagedAssetName(in, "asset"); got != want {
			t.Errorf("ManagedAssetName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUniqueAssetName(t *testing.T) {
	used := map[string]bool{}
	if got := UniqueAssetName(used, "a.png"); got != "a.png" {
		t.Fatalf("first = %q", got)
	}
	if got := UniqueAssetName(used, "A.png"); got != "A_2.png" {
		t.Fatalf("second = %q", got)
	}
}

func TestNewNoteID(t *testing.T) {
	id := NewNoteID()
	if len(id) != 11 || id[0] != 'n' {
		t.Fatalf("unexpected noteId %q", id)
	}
}
