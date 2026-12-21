package service

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestParseRegOutput(t *testing.T) {
	out := "\r\nHKEY_CURRENT_USER\\Software\\Microsoft\\Windows\\CurrentVersion\\Explorer\\FileExts\\.pptx\\UserChoice\r\n" +
		"    ProgId    REG_SZ    PowerPoint.Show.12\r\n\r\n"
	if got := parseRegOutput(out, "ProgId"); got != "PowerPoint.Show.12" {
		t.Fatalf("ProgId = %q", got)
	}
	// 值名稱不符時不應誤抓其他資料列。
	if got := parseRegOutput(out, "Hash"); got != "" {
		t.Fatalf("unexpected match for unknown value: %q", got)
	}

	// 預設值（/ve）會顯示為 (Default)。
	ve := "\r\nHKEY_LOCAL_MACHINE\\SOFTWARE\\...\\App Paths\\WINWORD.EXE\r\n" +
		"    (Default)    REG_SZ    C:\\Program Files\\Microsoft Office\\root\\Office16\\WINWORD.EXE\r\n"
	if got := parseRegOutput(ve, ""); got != `C:\Program Files\Microsoft Office\root\Office16\WINWORD.EXE` {
		t.Fatalf("default value = %q", got)
	}

	// reg.exe 對「沒有設定」的預設值會印出在地化的提示，必須視為空，
	// 否則會被誤判成「有預設關聯」。
	for _, unset := range []string{
		"(value not set)",
		"(數值未設定)",
		"(值未設定)",
	} {
		raw := "\r\nHKEY_CURRENT_USER\\SOFTWARE\\Classes\\.pptx\r\n" +
			"    (Default)    REG_SZ    " + unset + "\r\n"
		if got := parseRegOutput(raw, ""); got != "" {
			t.Fatalf("unset default value %q must resolve to empty, got %q", unset, got)
		}
	}
}

func TestFriendlyProgIDName(t *testing.T) {
	cases := map[string]string{
		"PowerPoint.Show.12": "Microsoft PowerPoint",
		"Word.Document.12":   "Microsoft Word",
		"Excel.Sheet.12":     "Microsoft Excel",
		"KWPP.PPTX":          "WPS Office",
		"kwps.docx":          "WPS Office",
		"LibreOffice.pptx":   "LibreOffice",
		"ASC.Show.12":        "ONLYOFFICE",
		"ASC.Document.12":    "ONLYOFFICE",
		"ASC.Sheet.12":       "ONLYOFFICE",
		"ChromeHTML":         "Google Chrome",
		"MSEdgeHTML":         "Microsoft Edge",
		"Unknown.Thing":      "",
		"":                   "",
	}
	for progID, want := range cases {
		if got := friendlyProgIDName(progID); got != want {
			t.Fatalf("friendlyProgIDName(%q) = %q, want %q", progID, got, want)
		}
	}
}

func TestFileURL(t *testing.T) {
	if runtime.GOOS == "windows" {
		if got := fileURL(`D:\ai\BadUSB 攻擊[1215].pptx`); got != "file:///D:/ai/BadUSB%20%E6%94%BB%E6%93%8A%5B1215%5D.pptx" {
			t.Fatalf("fileURL = %q", got)
		}
		return
	}
	if got := fileURL("/tmp/a b.pptx"); got != "file:///tmp/a%20b.pptx" {
		t.Fatalf("fileURL = %q", got)
	}
}

func TestOpenLocalFileRejectsMissingTarget(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope.pptx")
	if err := OpenLocalFile(missing, "default"); !errors.Is(err, ErrOpenTargetMissing) {
		t.Fatalf("expected ErrOpenTargetMissing, got %v", err)
	}
}

func TestOpenLocalFileRejectsUnknownOpener(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.pptx")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ResetOfficeOpenersCache()
	if err := OpenLocalFile(path, "definitely-not-installed"); !errors.Is(err, ErrOpenerUnavailable) {
		t.Fatalf("expected ErrOpenerUnavailable, got %v", err)
	}
}

// 清單第一個永遠是「系統預設」，且一律支援該副檔名（不受延伸名過濾影響）。
func TestOpenersAlwaysStartWithDefault(t *testing.T) {
	ResetOfficeOpenersCache()
	defer ResetOfficeOpenersCache()

	openers := AvailableOfficeOpeners("pptx")
	if len(openers) == 0 {
		t.Fatal("expected at least the default opener")
	}
	first := openers[0]
	if first.ID != OpenerKindDefault || first.Kind != OpenerKindDefault {
		t.Fatalf("first opener must be the system default, got %+v", first)
	}
	if !first.supports("pptx") || !first.supports("docx") {
		t.Fatal("default opener must support every extension")
	}
	if !strings.HasPrefix(first.Name, "系統預設程式") {
		t.Fatalf("unexpected default name %q", first.Name)
	}

	// 除預設與原生「開啟方式」外，列出的程式都必須支援查詢的副檔名。
	for _, o := range openers[1:] {
		if o.Kind == OpenerKindChooser {
			continue
		}
		if !o.supports("pptx") {
			t.Fatalf("opener %s does not support pptx but was listed", o.ID)
		}
		if o.exe == "" {
			t.Fatalf("opener %s has empty executable path", o.ID)
		}
	}
}

func TestOpenersFilteredByExtension(t *testing.T) {
	ResetOfficeOpenersCache()
	defer ResetOfficeOpenersCache()

	for _, o := range AvailableOfficeOpeners("csv")[1:] {
		if o.Kind == OpenerKindChooser {
			continue
		}
		if !o.supports("csv") {
			t.Fatalf("opener %s listed for csv but does not support it", o.ID)
		}
	}
}

// 沒有使用者層級關聯時，預設選項要帶提示（避免使用者以為按了就會開）。
func TestDefaultOpenerHintsWhenUnresolved(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("只有 Windows 會查詢使用者層級的預設關聯")
	}
	ResetOfficeOpenersCache()
	defer ResetOfficeOpenersCache()

	for _, o := range AvailableOfficeOpeners("pptx") {
		if o.ID != OpenerKindDefault {
			continue
		}
		name, resolved := defaultAssociation("pptx")
		if resolved && name != "" && !strings.Contains(o.Name, name) {
			t.Fatalf("resolved association %q missing from %q", name, o.Name)
		}
		if !resolved && o.Hint == "" {
			t.Fatal("unresolved association must carry a hint")
		}
		if resolved && o.Hint != "" {
			t.Fatalf("resolved association should not carry a hint, got %q", o.Hint)
		}
	}
}

// Windows 上除了系統預設，還要提供原生的「開啟方式」對話框選項。
func TestSystemChooserOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("只有 Windows 有 OpenAs_RunDLL")
	}
	ResetOfficeOpenersCache()
	defer ResetOfficeOpenersCache()

	openers := AvailableOfficeOpeners("pptx")
	if len(openers) < 2 {
		t.Fatalf("expected default + chooser, got %d openers", len(openers))
	}
	chooser := openers[1]
	if chooser.ID != systemChooserID || chooser.Kind != OpenerKindChooser {
		t.Fatalf("second opener must be the system chooser, got %+v", chooser)
	}
	if chooser.Hint == "" {
		t.Fatal("system chooser should explain what it does")
	}
	if !chooser.supports("xlsx") {
		t.Fatal("system chooser must support every extension")
	}
}

// 原生「開啟方式」走的是自己的啟動路徑，不會因為沒有 exe 而被拒絕。
func TestOpenLocalFileRoutesChooser(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("只有 Windows 有 OpenAs_RunDLL")
	}
	if _, ok := systemChooser(); !ok {
		t.Skip("這個平台沒有系統開啟方式對話框")
	}
	if ErrOpenerUnavailable == nil {
		t.Fatal("sanity")
	}
	// 不真的呼叫 openWithChooser（會彈出視窗），只確認路由不會因缺 exe 而失敗。
	for _, o := range AvailableOfficeOpeners("pptx") {
		if o.ID == systemChooserID && o.exe != "" {
			t.Fatalf("system chooser must not carry an executable, got %q", o.exe)
		}
	}
}
