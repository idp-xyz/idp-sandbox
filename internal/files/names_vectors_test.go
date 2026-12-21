package files

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

// The shared test vectors of the file-name rules (platform docs/adr/name-vectors-design.md). This repository is the producer: with -update the test writes
// testdata/names.json from the implementation; without it, the test asserts that the implementation still equals the file. idp-host and idp-workspace keep a
// byte-for-byte copy (tools/platform.py check compares them) and assert their own rules against it.
var updateNames = flag.Bool("update", false, "rewrite testdata/names.json from the implementation")

const namesFile = "testdata/names.json"

type safeVector struct {
	InHex  string `json:"inHex"`
	OutHex string `json:"outHex"`
	Note   string `json:"note"`
}

type exportVector struct {
	InHex  string `json:"inHex"`
	Ext    string `json:"ext"`
	OutHex string `json:"outHex"`
	Note   string `json:"note"`
}

type nameVectors struct {
	Version    int            `json:"version"`
	Note       string         `json:"note"`
	NotShown   [][2]int       `json:"notShown"`
	SafeName   []safeVector   `json:"safeName"`
	ExportName []exportVector `json:"exportName"`
}

// notShownIntervals scans every code point (the surrogates are left out: a Go string cannot hold one) and returns the closed intervals pred accepts.
func notShownIntervals(pred func(rune) bool) [][2]int {
	var out [][2]int
	start := -1
	for cp := 0; cp <= 0x10FFFF+1; cp++ {
		in := cp <= 0x10FFFF && !(cp >= 0xD800 && cp <= 0xDFFF) && pred(rune(cp))
		switch {
		case in && start < 0:
			start = cp
		case !in && start >= 0:
			out = append(out, [2]int{start, cp - 1})
			start = -1
		}
	}
	return out
}

func hx(s string) string { return hex.EncodeToString([]byte(s)) }

func TestNameVectors(t *testing.T) {
	want := buildNameVectors()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(want); err != nil {
		t.Fatal(err)
	}
	if *updateNames {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(namesFile, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s: %d intervals, %d safeName, %d exportName", namesFile, len(want.NotShown), len(want.SafeName), len(want.ExportName))
		return
	}
	got, err := os.ReadFile(namesFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, buf.Bytes()) {
		t.Fatalf("%s is not what the implementation makes (go test ./internal/files -run TestNameVectors -update rewrites it, and the two copies in idp-host and idp-workspace must follow)", namesFile)
	}
}

func buildNameVectors() nameVectors {
	v := nameVectors{
		Version: 1,
		Note: "Shared by idp-sandbox (producer: go test ./internal/files -run TestNameVectors -update), idp-host and idp-workspace (byte-for-byte copies). " +
			"notShown: closed code-point intervals of the characters a name must not carry because they are not displayed; the scan covers 0..0x10FFFF without the surrogates D800-DFFF, " +
			"which a Go string cannot hold. In and out are the lower-case hex of UTF-8 bytes, so the file is ASCII and can carry invalid UTF-8.",
		NotShown: notShownIntervals(notShown),
	}
	safe := func(in, note string) { v.SafeName = append(v.SafeName, safeVector{hx(in), hx(SafeName(in)), note}) }
	exp := func(in, ext, note string) {
		v.ExportName = append(v.ExportName, exportVector{hx(in), ext, hx(ExportName(in, ext)), note})
	}
	both := func(in, note string) { safe(in, note); exp(in, ".pdf", note) }

	safe("report.pdf", "an ordinary name is kept as it is")
	safe("", "an empty name has nothing left")
	safe("   ", "a name of spaces has nothing left")
	safe(".", "a single dot is not a name")
	safe("..", "two dots are not a name")
	safe("...", "dots only are not a name")
	safe(".hidden.txt", "a leading dot is taken off")
	safe("..hidden", "all leading dots are taken off")
	safe("  report.pdf  ", "spaces at both ends are trimmed")
	safe("\u00a0report.pdf", "a leading no-break space is trimmed (U+00A0 is white space to TrimSpace)")
	safe("a/b/c.txt", "only the last path element is kept")
	safe("a\\b\\c.txt", "a backslash path is cut to its last element")
	safe("/etc/passwd", "an absolute path is cut to its last element")
	safe("../../etc/passwd", "a climbing path is cut to its last element")
	safe("dir/", "a trailing slash leaves the directory element")
	safe("/", "a lone slash is the root: its base is a slash, which is dropped")
	safe("a:b*c?d\"e<f>g|h.txt", "the characters / : * ? \" < > | are dropped")
	safe("a\x00b.txt", "NUL is dropped")
	safe("a\x01\x1f\tb\r\nc.txt", "control characters, tab and line ends are dropped")
	safe("a\x7fb.txt", "DEL is dropped")
	safe("a\u0080\u0085\u009fb.txt", "the C1 controls U+0080-009F (U+0085 is NEL) are dropped")
	safe("a\u00a0b.txt", "a no-break space inside a name is kept")
	safe("a\u2028b\u2029c.txt", "the line and paragraph separators are dropped")
	safe("invoice\u202efdp.exe", "N1: right-to-left override is dropped, so the name cannot read invoiceexe.pdf")
	safe("a\u202a\u202b\u202c\u202d\u202eb", "the bidi embeddings and overrides U+202A-202E are dropped")
	safe("a\u2066\u2067\u2068\u2069b", "the bidi isolates U+2066-2069 are dropped")
	safe("a\u200b\u200c\u200d\u200e\u200fb", "the zero-width characters and direction marks U+200B-200F are dropped")
	safe("a\ufeffb", "the byte order mark U+FEFF is dropped")
	safe("a\u2060b", "the word joiner U+2060 is dropped")
	safe("a\u2061\u2062\u2063\u2064b", "the invisible operators U+2061-2064 are dropped")
	safe("a\u206a\u206fb", "the deprecated format characters U+206A-206F are dropped")
	safe("a\u00adb", "the soft hyphen U+00AD is dropped")
	safe("a\u180eb", "the Mongolian vowel separator U+180E is dropped")
	safe("a\u180bb\u180c\u180d\u180f", "the Mongolian free variation selectors are dropped")
	safe("a\U000e0001b\U000e0041\U000e007f", "the tag characters U+E0000-E007F are dropped")
	safe("a\ufe00b\ufe0f", "the variation selectors U+FE00-FE0F are dropped")
	safe("a\U000e0100b\U000e01ef", "the variation selectors U+E0100-E01EF are dropped")
	safe("a\u034fb", "the combining grapheme joiner U+034F is dropped")
	safe("a\u115f\u1160b", "the Hangul choseong and jungseong fillers U+115F, U+1160 are dropped")
	safe("a\u3164\uffa0b", "the Hangul filler U+3164 and the half-width filler U+FFA0 are dropped")
	safe("a\u17b4\u17b5b", "the Khmer inherent vowels U+17B4, U+17B5 are dropped")
	safe("a\ufff9\ufffa\ufffbb", "the interlinear annotation marks U+FFF9-FFFB are dropped")
	safe("a\ufffdb", "a replacement character that was written as one is kept by SafeName")
	safe("a\xffb.txt", "an invalid UTF-8 byte reads as U+FFFD and SafeName keeps that character")
	safe("a\xc3b\xe2\x82", "a truncated multi-byte sequence reads as U+FFFD, one per bad byte")
	safe("\xef\xbb\xbfreport.txt", "a byte order mark written in UTF-8 is dropped")
	safe("\u6536\u5165\u62a5\u544a.xlsx", "Chinese characters are kept")
	safe("\uff21\uff22\uff23\uff0e\u0074\u0078\u0074", "full-width letters and a full-width full stop are kept (NFKC is HOST's finalName, not part of SafeName)")
	safe("\uff0f\uff3c", "a full-width solidus and backslash are not separators here and are kept")
	safe("smile \U0001f600.png", "an emoji without a variation selector is kept")
	safe("heart \u2764\ufe0f.png", "an emoji with VS16 loses the selector and keeps the heart: the ordinary-name effect of D253")
	safe("flag \U0001f1e8\U0001f1f3.png", "regional indicators are kept")
	safe("family \U0001f468\u200d\U0001f469\u200d\U0001f467.png", "an emoji sequence joined by ZWJ loses the joiners: the ordinary-name effect of D253")
	safe("\ud55c\uad6d\uc5b4.txt", "precomposed Hangul syllables are kept")
	safe("\u1112\u1161\u11ab.txt", "conjoining Hangul jamo are kept (only the fillers go)")
	safe("a\u0301.txt", "a combining acute accent is kept")
	safe("v1.2 report.docx", "dots inside a name are kept")
	safe(strings.Repeat("a", 200), "200 bytes are kept")
	safe(strings.Repeat("a", 201), "201 bytes are cut to 200")
	safe(strings.Repeat("a", 300)+".pdf", "an over-long name keeps its extension and is cut to 200 bytes in all")
	safe(strings.Repeat("a", 300)+"."+strings.Repeat("b", 20), "an extension of 21 bytes (dot included) is cut with the rest")
	safe(strings.Repeat("a", 300)+"."+strings.Repeat("b", 19), "an extension of 20 bytes (dot included) is kept")
	safe(strings.Repeat("a", 199)+"\u6536", "a 3-byte character that ends at byte 202 is dropped whole: the cut never splits a character")
	safe(strings.Repeat("a", 198)+"\u6536\u6536", "the cut falls inside a 3-byte character at 200: back to the character's start")
	safe(strings.Repeat("a", 197)+"\u6536\u6536.txt", "the cut with an extension falls inside a character")
	safe(strings.Repeat("\u6536", 70), "70 characters of 3 bytes: 210 bytes cut at a boundary to 198")
	safe(strings.Repeat("\U0001f600", 60), "60 emoji of 4 bytes: 240 bytes cut at a boundary to 200")
	safe("   "+strings.Repeat("a", 205)+"   ", "trimming comes before the cut")

	exp("report", ".pdf", "an ordinary name gets the extension")
	exp("report", ".md", "an ordinary name gets .md")
	exp("report.docx", ".pdf", "an existing plain extension is cut off and the forced one put on")
	exp("report.pdf", ".pdf", "the forced extension already there stays once")
	exp("report.md", ".pdf", "a .md name exported as a PDF")
	exp("report.pdf", ".md", "a .pdf name exported as markdown")
	exp("v1.2 report", ".pdf", "'.2 report' is not a plain extension (a space), so it stays")
	exp("v1.2", ".pdf", "'.2' is a plain extension and is cut off")
	exp("notes.abcdef", ".pdf", "an extension of six letters is not plain and stays")
	exp("notes.abcde", ".pdf", "an extension of five letters is plain and is cut off")
	exp("", ".pdf", "an empty name is document")
	exp("   ", ".md", "a name of spaces is document")
	exp(".", ".pdf", "a single dot is document")
	exp("..", ".pdf", "two dots are document")
	exp(".pdf", ".pdf", "a name that is only an extension is document")
	exp(".hidden", ".pdf", "a leading dot is taken off, and .hidden is not cut as an extension")
	exp("report. ", ".pdf", "a trailing dot and space are trimmed")
	exp("report .", ".pdf", "a trailing space-dot is trimmed")
	exp("a/b/c", ".pdf", "only the last path element is kept")
	exp("a\\b\\c.txt", ".pdf", "a backslash path is cut to its last element")
	exp("../../etc/passwd", ".pdf", "a climbing path is cut to its last element")
	exp("a:b*c?d\"e<f>g|h", ".pdf", "the characters / : * ? \" < > | are dropped")
	exp("a\x00\x1f\x7f\u0085b", ".pdf", "NUL, controls, DEL and a C1 control are dropped")
	exp("a\u2028b\u2029c", ".pdf", "the line and paragraph separators are dropped")
	exp("a\ufffdb", ".pdf", "a replacement character is dropped by ExportName (unlike SafeName)")
	exp("a\xffb", ".pdf", "an invalid UTF-8 byte is dropped, because it reads as U+FFFD")
	exp("\xff\xfe", ".pdf", "a name of invalid bytes only is document")
	exp("invoice\u202efdp", ".pdf", "N1: right-to-left override is dropped")
	exp("a\u2066b\u2069c\u200bd\ufeffe\u00adf\u180eg\u2060h", ".pdf", "isolates, zero-width, BOM, soft hyphen, U+180E and the word joiner are dropped")
	exp("a\U000e0041b\ufe0fc\U000e0100d\u034fe", ".pdf", "tag characters, variation selectors and the grapheme joiner are dropped")
	exp("a\u115f\u1160\u3164\uffa0b\u17b4\u17b5c", ".pdf", "the Hangul fillers and the Khmer inherent vowels are dropped")
	exp("\u6536\u5165\u62a5\u544a", ".pdf", "Chinese is kept")
	exp("\uff21\uff22\uff23", ".md", "full-width letters are kept (NFKC is HOST's exportFinal, not ExportName)")
	exp("smile \U0001f600", ".pdf", "an emoji is kept")
	exp("heart \u2764\ufe0f", ".pdf", "VS16 is dropped and the heart kept")
	exp(strings.Repeat("a", 116), ".pdf", "116 bytes plus .pdf is exactly 120")
	exp(strings.Repeat("a", 117), ".pdf", "117 bytes are cut to 116 so that the name is at most 120 with .pdf")
	exp(strings.Repeat("a", 117), ".md", "117 bytes are kept with .md (3 bytes)")
	exp(strings.Repeat("a", 118), ".md", "118 bytes are cut to 117 with .md")
	exp(strings.Repeat("a", 114)+"\u6536", ".pdf", "a 3-byte character that would cross the 116 limit is dropped whole")
	exp(strings.Repeat("\u6536", 50), ".pdf", "50 characters of 3 bytes: cut at a boundary to 114")
	exp(strings.Repeat("a", 115)+" b", ".pdf", "a cut that leaves a trailing space is NOT trimmed by ExportName (HOST's exportFinal settles it by a second pass)")
	exp(strings.Repeat("a", 115)+".b", ".pdf", "115 bytes then .b: .b is a plain extension and is cut off before the length limit applies")
	both("x"+string(rune(utf8.RuneError))+"y", "a replacement character written as U+FFFD: kept by SafeName, dropped by ExportName")
	return v
}

type namesFileShape struct {
	NotShown   [][2]int       `json:"notShown"`
	SafeName   []safeVector   `json:"safeName"`
	ExportName []exportVector `json:"exportName"`
}

func readNamesFile(t *testing.T) namesFileShape {
	t.Helper()
	raw, err := os.ReadFile(namesFile)
	if err != nil {
		t.Fatal(err)
	}
	var f namesFileShape
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

// TestTheNotShownSetIsTheSharedOne is N1: the set of characters this repository drops from a name, over every code point, is the shared set.
func TestTheNotShownSetIsTheSharedOne(t *testing.T) {
	f := readNamesFile(t)
	inFile := func(cp int) bool {
		for _, iv := range f.NotShown {
			if cp >= iv[0] && cp <= iv[1] {
				return true
			}
		}
		return false
	}
	var diff []string
	for cp := 0; cp <= 0x10FFFF; cp++ {
		if cp >= 0xD800 && cp <= 0xDFFF {
			continue
		}
		if mine := notShown(rune(cp)); mine != inFile(cp) {
			diff = append(diff, fmt.Sprintf("U+%04X (this repository drops it: %v, the shared file: %v)", cp, mine, inFile(cp)))
		}
	}
	if len(diff) > 0 {
		if len(diff) > 20 {
			diff = append(diff[:20], fmt.Sprintf("... and %d more", len(diff)-20))
		}
		t.Fatalf("the not-shown set differs from names.json:\n%s", strings.Join(diff, "\n"))
	}
}

func unhex(t *testing.T, h string) string {
	t.Helper()
	b, err := hex.DecodeString(h)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestSafeNameFollowsTheSharedVectors is N2.
func TestSafeNameFollowsTheSharedVectors(t *testing.T) {
	for _, v := range readNamesFile(t).SafeName {
		if got := SafeName(unhex(t, v.InHex)); got != unhex(t, v.OutHex) {
			t.Errorf("SafeName(%s) = %x, want %s (%s)", v.InHex, got, v.OutHex, v.Note)
		}
	}
}

// TestExportNameFollowsTheSharedVectors is N3 on this side.
func TestExportNameFollowsTheSharedVectors(t *testing.T) {
	for _, v := range readNamesFile(t).ExportName {
		if got := ExportName(unhex(t, v.InHex), v.Ext); got != unhex(t, v.OutHex) {
			t.Errorf("ExportName(%s, %q) = %x, want %s (%s)", v.InHex, v.Ext, got, v.OutHex, v.Note)
		}
	}
}
