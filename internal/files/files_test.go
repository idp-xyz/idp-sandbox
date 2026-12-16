package files

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// Ticket returns an unsigned ticket-shaped string with these claims (the sandbox never verifies the signature).
func Ticket(tenant, sub, kind string) string {
	b, _ := json.Marshal(map[string]string{"tenant_id": tenant, "sub": sub, "kind": kind})
	return "eyJhbGciOiJFUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(b) + ".c2ln"
}

func ooxml(t *testing.T, parts map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for n, d := range parts {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(d)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestTicketsAreTheCallersAndOfTheirKind(t *testing.T) {
	r := Ticket("acme", "bob", "read")
	if err := For(r, "read", "acme/bob"); err != nil {
		t.Fatal(err)
	}
	if err := For(r, "write", "acme/bob"); !errors.Is(err, ErrTicket) {
		t.Fatalf("a read ticket was taken for a write: %v", err)
	}
	if err := For(r, "read", "acme/alice"); !errors.Is(err, ErrNotYours) {
		t.Fatalf("someone else's ticket was taken: %v", err)
	}
	if err := For(r, "read", "other/bob"); !errors.Is(err, ErrNotYours) {
		t.Fatalf("another tenant's ticket was taken: %v", err)
	}
	for _, bad := range []string{"attachment:1", "output", "a.b", "a.!!.c", Ticket("acme", "", "read"), Ticket("acme", "bob", "admin"), strings.Repeat("a", 8193)} {
		if err := For(bad, "read", "acme/bob"); !errors.Is(err, ErrTicket) {
			t.Fatalf("%.40q was taken: %v", bad, err)
		}
	}
}

func TestCheckRefusesWhatThePlatformDoesNotMove(t *testing.T) {
	doc := ooxml(t, map[string][]byte{"[Content_Types].xml": []byte("<Types/>"), "word/document.xml": []byte("<w:document/>")})
	if err := Check("报价单.docx", doc); err != nil {
		t.Fatalf("a docx was refused: %v", err)
	}
	if err := Check("a.DOCX", doc); err != nil {
		t.Fatalf("the extension's case matters: %v", err)
	}
	bomb := ooxml(t, map[string][]byte{"word/document.xml": bytes.Repeat([]byte{'a'}, 8<<20)})
	cases := map[string][]byte{
		"a.docm": doc, // macro-enabled format
		"a.exe":  []byte("MZ"),
		"a.xlsx": []byte("not a zip"),
		"b.docx": ooxml(t, map[string][]byte{"word/vbaProject.bin": {1}}),
		"c.docx": ooxml(t, map[string][]byte{"../evil": {1}}),
		"d.docx": bomb,
		"a.pdf":  []byte("PK\x03\x04"),
		"a.png":  []byte("GIF89a"),
		"a.txt":  []byte("text\x00with a nul"),
		"a.csv":  []byte{0xff, 0xfe, 'a'},
		"noext":  []byte("x"),
	}
	for name, data := range cases {
		if err := Check(name, data); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	for name, data := range map[string][]byte{"a.pdf": []byte("%PDF-1.7"), "a.png": []byte("\x89PNG\r\n\x1a\nx"), "a.jpg": {0xff, 0xd8, 0xff, 0xe0}, "a.md": []byte("# 标题")} {
		if err := Check(name, data); err != nil {
			t.Errorf("%s was refused: %v", name, err)
		}
	}
}

func TestSafeNameKeepsOneElement(t *testing.T) {
	for in, want := range map[string]string{"../../etc/passwd": "passwd", `C:\x\报价单.docx`: "报价单.docx", "a\x00b?.txt": "ab.txt", ".hidden.md": "hidden.md", " out.xlsx ": "out.xlsx"} {
		if got := SafeName(in); got != want {
			t.Errorf("SafeName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := SafeName(strings.Repeat("长", 100) + ".docx"); len(got) > 200 || !strings.HasSuffix(got, ".docx") || !utf8.ValidString(got) {
		t.Errorf("a long name is kept at %d bytes: %q", len(got), got)
	}
}

func TestClientPresentsTheTicketAndReadsTheFile(t *testing.T) {
	ticket := Ticket("acme", "bob", "read")
	var posted []byte
	ws := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+ticket {
			http.Error(w, `{"error":{"message":"bad ticket"}}`, http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/f/content":
			w.Header().Set("Idp-File-Ref", "file-1")
			w.Header().Set("Idp-File-Sha256", "abc")
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Disposition", `attachment; filename*=UTF-8''%E7%AC%94%E8%AE%B0.txt`)
			_, _ = w.Write([]byte("hello\x00\xff"))
		case r.Method == http.MethodPost && r.URL.Path == "/f":
			posted, _ = io.ReadAll(r.Body)
			if r.Header.Get("Content-Disposition") == "" {
				http.Error(w, "no name", 400)
				return
			}
			_ = json.NewEncoder(w).Encode(File{Ref: "file-2", Name: "out.txt", Size: int64(len(posted))})
		default:
			http.Error(w, `{"error":{"message":"no such route"}}`, http.StatusNotFound)
		}
	}))
	defer ws.Close()
	c := NewClient(ws.URL+"/f/", 1<<20)
	f, data, err := c.Get(context.Background(), ticket)
	if err != nil || string(data) != "hello\x00\xff" || f.Name != "笔记.txt" || f.Ref != "file-1" {
		t.Fatalf("%+v %q %v", f, data, err)
	}
	out, err := c.Put(context.Background(), ticket, "out.txt", "text/plain", []byte{0, 1, 2})
	if err != nil || out.Ref != "file-2" || !bytes.Equal(posted, []byte{0, 1, 2}) {
		t.Fatalf("%+v %v %v", out, posted, err)
	}
	if _, _, err := c.Get(context.Background(), Ticket("acme", "eve", "read")); !errors.Is(err, ErrTicket) {
		t.Fatalf("a refused ticket: %v", err)
	}
	small := NewClient(ws.URL+"/f", 4)
	if _, _, err := small.Get(context.Background(), ticket); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("a file over the limit: %v", err)
	}
}

// E4: the name of a file made by document_export: one path element, no control, bidi or format characters, the
// extension forced (the old one stripped, then .pdf or .md appended), at most 120 bytes.
func TestExportName(t *testing.T) {
	long := strings.Repeat("长", 80) // 240 bytes
	for _, c := range []struct{ in, ext, want string }{
		{"../../x.sh", ".pdf", "x.pdf"},
		{`..\..\win\x.bat`, ".pdf", "x.pdf"},
		{"/etc/passwd", ".md", "passwd.md"},
		{"report.pdf", ".pdf", "report.pdf"},
		{"report.md", ".pdf", "report.pdf"},
		{"report", ".md", "report.md"},
		{"v1.2 report", ".pdf", "v1.2 report.pdf"}, // ".2 report" is not an extension
		{"a\u202eb\u202ac.exe", ".pdf", "abc.pdf"},
		{"a\u2066b\u2069\u200bc\u200fd\ufeffe", ".pdf", "abcde.pdf"},
		{"a\x00b\x1bc\x7fd\u0085e\r\nf", ".pdf", "abcdef.pdf"},
		{"a\u2028b\u2029c", ".pdf", "abc.pdf"},
		{`a:b*c?"d<e>f|g`, ".pdf", "abcdefg.pdf"},
		{"...hidden", ".pdf", "hidden.pdf"},
		{"  spaced  .txt ", ".md", "spaced.md"},
		{"", ".pdf", "document.pdf"},
		{"\u202e\u200b", ".pdf", "document.pdf"},
		{"..", ".md", "document.md"},
		{"报价单-修订.docx", ".pdf", "报价单-修订.pdf"},
		{"a\u2061b\u2064c\u206ad\u206fe", ".pdf", "abcde.pdf"},         // invisible operators, deprecated format characters
		{"a\u00adb\u180ec\ufff9d\ufffbe", ".pdf", "abcde.pdf"},         // soft hyphen, Mongolian vowel separator, interlinear annotation
		{"a\U000e0041b\U000e007fc\U000e0001d", ".pdf", "abcd.pdf"},     // tag characters
		{"a\u0600b\u070fc\u200cd\u200de\u061cf", ".pdf", "abcdef.pdf"}, // Arabic number signs, joiners, the Arabic letter mark
	} {
		if got := ExportName(c.in, c.ext); got != c.want {
			t.Errorf("ExportName(%q, %q) = %q, want %q", c.in, c.ext, got, c.want)
		}
	}
	got := ExportName(long+".docx", ".pdf")
	if len(got) > 120 || !strings.HasSuffix(got, ".pdf") || !utf8.ValidString(got) || !strings.HasPrefix(got, "长长") {
		t.Errorf("a long name: %d bytes %q", len(got), got)
	}
	if got := ExportName(strings.Repeat("a", 500), ".md"); len(got) != 120 || !strings.HasSuffix(got, ".md") {
		t.Errorf("%d bytes", len(got))
	}
}

// Every character of the Unicode category Cf is stripped, whatever the list says.
func TestExportNameStripsEveryFormatCharacter(t *testing.T) {
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if !unicode.Is(unicode.Cf, r) {
			continue
		}
		if got := ExportName("a"+string(r)+"b", ".pdf"); got != "ab.pdf" {
			t.Fatalf("U+%04X is kept: %q", r, got)
		}
	}
}

// D253: what is not shown is more than the Cf characters: the variation selectors, the combining grapheme joiner, the Hangul fillers, the Mongolian free
// variation selectors and the Khmer inherent vowels are taken out of a name as the Cf ones are (the Unicode properties, not a list).
func TestEveryCharacterThatIsNotShownIsTakenOutOfAName(t *testing.T) {
	n := 0
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if !(unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) || unicode.Is(unicode.Variation_Selector, r)) {
			continue
		}
		n++
		if got := ExportName("a"+string(r)+"b", ".pdf"); got != "ab.pdf" {
			t.Fatalf("ExportName keeps U+%04X: %q", r, got)
		}
		if got := SafeName("a" + string(r) + "b"); got != "ab" {
			t.Fatalf("SafeName keeps U+%04X: %q", r, got)
		}
	}
	for _, r := range []rune{0xFE0F, 0xE0100, 0x034F, 0x180B, 0x180F, 0x17B4, 0x17B5, 0x3164, 0x115F, 0x1160, 0xFFA0} {
		if SafeName("a"+string(r)+"b") != "ab" {
			t.Errorf("U+%04X is kept", r)
		}
	}
	if n < 400 {
		t.Errorf("only %d characters were looked at", n)
	}
}

// D257: a name is accepted only if the sandbox's cleaning changes nothing at all in it.
func TestNameUnchangedIsTrueOnlyForANameTheCleaningLeavesAlone(t *testing.T) {
	for in, want := range map[string]bool{
		"ok.docx": true, "\u62a5\u4ef7\u5355 (2).docx": true, "a b": true, strings.Repeat("a", 200): true,
		"": false, " ok.docx": false, "ok.docx ": false, ".hidden": false, "../ok.docx": false, `a\b.docx`: false, "a/b": false, `J2BL"OCK`: false,
		"J2BL\u200bOCK": false, "J2BL\uFE0FOCK": false, "a\u0000b": false, "a\uFFFDb": true, strings.Repeat("a", 201): false, ".": false, "..": false,
	} {
		if got := NameUnchanged(in); got != want {
			t.Errorf("NameUnchanged(%q) = %v, want %v", in, got, want)
		}
	}
}

// D41: the sandbox cleans a name as the Workspace does, format characters (Unicode Cf) included, and says when its cleaning of the characters changes the name.
func TestSafeNameTakesFormatCharactersOutLikeTheWorkspace(t *testing.T) {
	for in, want := range map[string]string{
		"J2BL\u200bOCK.docx":     "J2BLOCK.docx",
		"invoice\u202efdp.exe":   "invoicefdp.exe",
		"a\u00adb\u2060c\ufeffd": "abcd",
		"x\U000E0041y.md":        "xy.md",
		"\u200b\u202e":           "",
		"plain 报价单.docx":         "plain 报价单.docx",
	} {
		if got := SafeName(in); got != want {
			t.Errorf("SafeName(%q) = %q, want %q", in, got, want)
		}
	}
}

// 附三.11: what the Workspace answered that is not a refusal of 4xx is not known to have failed: the file may have been taken
func TestADeliveryThatMayHaveBeenTakenIsNotAFailure(t *testing.T) {
	for name, tc := range map[string]struct {
		code    int
		body    string
		unknown bool
	}{
		"a 502":               {502, "bad gateway", true},
		"a 500":               {500, `{"error":{"message":"x"}}`, true},
		"a 200 with junk":     {200, "<html>", true},
		"a 200 without a ref": {200, `{"name":"a"}`, true},
		"a 400":               {400, `{"error":{"message":"no"}}`, false},
		"a 409":               {409, `{"error":{"message":"gone"}}`, false},
		"a 403":               {403, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			_, err := NewClient(srv.URL, 1<<20).Put(context.Background(), Ticket("a", "b", "write"), "x.txt", "text/plain", []byte("x"))
			if err == nil || errors.Is(err, ErrNoAnswer) != tc.unknown {
				t.Fatalf("%v", err)
			}
			// the words of the error are what they were before the switch existed (a sandbox with it off is byte for byte as it was)
			if tc.code >= 500 && !strings.Contains(err.Error(), "the Workspace refused the file") {
				t.Errorf("%q", err.Error())
			}
			if tc.body == "<html>" && err.Error() != "the Workspace's answer has no file reference" {
				t.Errorf("%q", err.Error())
			}
		})
	}
	// and a connection that fails
	srv := httptest.NewServer(nil)
	srv.Close()
	if _, err := NewClient(srv.URL, 1<<20).Put(context.Background(), Ticket("a", "b", "write"), "x.txt", "text/plain", []byte("x")); !errors.Is(err, ErrNoAnswer) {
		t.Fatalf("%v", err)
	}
}
