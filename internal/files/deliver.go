package files

// The structural half of B1 (delivered-files-design-v2.md section 3, the rows marked Go) and the metadata strip of the images.
// It runs in the sandbox service before a file is staged; the extractor container (deploy/filecheck) checks the rest, and both must
// say ok. Default deny: a file that cannot be read by these rules is refused, never repaired, and the one thing changed is an image's
// metadata, taken out before the bytes are hashed, so that what is checked, held and delivered is one sequence of bytes.

import (
	"bufio"
	"bytes"
	"compress/flate"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"hash"
	"hash/crc32"
	"io"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Verdicts of the delivery check (v2 section 2.2).
const (
	VerdictOK          = "ok"
	VerdictActive      = "active_content"
	VerdictUnreadable  = "unreadable"
	VerdictEncrypted   = "encrypted"
	VerdictNotAllowed  = "not_allowed"
	VerdictTooLarge    = "too_large"
	VerdictCheckTimout = "check_timeout"
	VerdictCheckOOM    = "check_oom"
	VerdictCheckFailed = "check_failed"
)

// Refusal is why a file is not delivered: a verdict and one word of the closed vocabulary (never text of the file).
type Refusal struct{ Verdict, Detail string }

func (r *Refusal) Error() string { return r.Verdict + ": " + r.Detail }

// GoDetails is the closed vocabulary of this file's refusals. TestGoRefusalDetailsAreFromTheClosedList checks every ref call against it.
var GoDetails = []string{
	"type.extension", "type.macro", "type.mismatch", "type.signature", "type.empty",
	"zip.layout", "zip.eocd", "zip.directory", "zip.gap", "zip.header", "zip.zip64", "zip.encrypted", "zip.method", "zip.symlink", "zip.name", "zip.duplicate",
	"zip.crc", "zip.size", "zip.part_size", "zip.total_size", "zip.ratio", "zip.entries", "zip.inflate",
	"xml.malformed", "xml.doctype", "xml.pi", "xml.encoding", "xml.depth",
	"ooxml.no_content_types", "ooxml.no_main", "ooxml.main_type", "ooxml.rels",
	"ooxml.macro", "ooxml.embedding", "ooxml.activex", "ooxml.addin", "ooxml.datasource", "ooxml.element",
	"ooxml.rel.external", "ooxml.rel.absolute",
	"ooxml.media.type", "ooxml.media.sniff", "ooxml.content_type", "ooxml.part.unknown", "ooxml.printer_size", "ooxml.nested",
	"pdf.eof", "pdf.trailing", "pdf.encrypted", "pdf.incremental", "pdf.xref", "pdf.linearized",
	"png.layout", "png.crc", "png.trailing", "png.apng", "png.pixels", "png.empty",
	"jpeg.layout", "jpeg.trailing", "jpeg.pixels",
	"text.utf16", "text.nul", "text.control", "text.encoding",
}

func ref(verdict, detail string) *Refusal { return &Refusal{verdict, detail} }

// limits of an OOXML package, by the bytes actually read (Z3); tests lower them.
var limits = struct{ part, total int64 }{64 << 20, 256 << 20}

const (
	maxPixels = 40_000_000
	xmlDepth  = 256
)

var (
	magicPDF = []byte("%PDF-")
	magicZip = []byte("PK\x03\x04")
	magicPNG = []byte("\x89PNG\r\n\x1a\n")
	magicJPG = []byte("\xff\xd8\xff")
	magicCFB = []byte{0xd0, 0xcf, 0x11, 0xe0}
)

// kindOf is what the first bytes say a file is.
func kindOf(b []byte) string {
	switch {
	case bytes.HasPrefix(b, magicPDF):
		return "pdf"
	case bytes.HasPrefix(b, magicZip), bytes.HasPrefix(b, []byte("PK\x05\x06")), bytes.HasPrefix(b, []byte("PK\x07\x08")):
		return "zip"
	case bytes.HasPrefix(b, magicPNG):
		return "png"
	case bytes.HasPrefix(b, magicJPG):
		return "jpeg"
	case bytes.HasPrefix(b, magicCFB):
		return "cfb"
	case bytes.HasPrefix(b, []byte("GIF8")), bytes.HasPrefix(b, []byte("MZ")), bytes.HasPrefix(b, []byte("\x7fELF")):
		return "other"
	}
	return ""
}

// CheckDelivery is the structural check of a file about to be delivered. It returns the bytes that are to be held, hashed, checked and
// delivered (the same bytes, but for an image: PNG and JPEG lose their metadata here) or the reason for refusing the file.
func CheckDelivery(name string, data []byte) ([]byte, *Refusal) {
	ext := strings.ToLower(path.Ext(name))
	if strings.Contains(" "+macroExtensions+" ", " "+ext+" ") || ext == ".dotx" || ext == ".xltx" || ext == ".potx" || ext == ".ppsx" || ext == ".potm" {
		return nil, ref(VerdictNotAllowed, "type.macro")
	}
	if _, ok := types[ext]; !ok {
		return nil, ref(VerdictNotAllowed, "type.extension")
	}
	switch ext {
	case ".docx", ".xlsx", ".pptx":
		return data, checkOOXML(ext, data, 0)
	case ".pdf":
		return data, checkPDF(data)
	case ".png":
		return stripPNG(data)
	case ".jpg", ".jpeg":
		return stripJPEG(data)
	}
	return data, checkText(data)
}

// mismatch says what a file whose first bytes are not those of its extension is: another type of the list, or nothing.
func mismatch(data []byte, want string) *Refusal {
	if k := kindOf(data); k != "" && k != want {
		if k == "cfb" && want == "zip" {
			return ref(VerdictEncrypted, "zip.encrypted")
		}
		return ref(VerdictNotAllowed, "type.mismatch")
	}
	if len(data) == 0 {
		return ref(VerdictUnreadable, "type.empty")
	}
	return ref(VerdictUnreadable, "type.signature")
}

// --- text (T2) ---

func checkText(data []byte) *Refusal {
	// txt, csv and md are not sniffed by their first bytes (a text that begins MZ or GIF8 is text): valid UTF-8 without the banned controls is all
	if bytes.HasPrefix(data, []byte{0xff, 0xfe}) || bytes.HasPrefix(data, []byte{0xfe, 0xff}) {
		return ref(VerdictUnreadable, "text.utf16")
	}
	if n := bytes.Count(data, []byte{0}); n > 0 {
		if n*4 >= len(data) {
			return ref(VerdictUnreadable, "text.utf16")
		}
		return ref(VerdictUnreadable, "text.nul")
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(data) {
		return ref(VerdictUnreadable, "text.encoding")
	}
	for _, r := range string(data) {
		if (r < 0x20 && r != '\t' && r != '\n' && r != '\r' && r != '\f') || (r >= 0x80 && r < 0xa0) {
			return ref(VerdictUnreadable, "text.control")
		}
	}
	return nil
}

// zeros says whether b is nothing but 0 bytes (the padding some tools leave at the end of an image).
func zeros(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// --- PNG (I1) ---

func stripPNG(data []byte) ([]byte, *Refusal) {
	if !bytes.HasPrefix(data, magicPNG) {
		return nil, mismatch(data, "png")
	}
	keep := map[string]bool{"IHDR": true, "PLTE": true, "IDAT": true, "IEND": true, "tRNS": true, "gAMA": true, "cHRM": true, "sRGB": true, "pHYs": true, "sBIT": true, "bKGD": true}
	out := append([]byte(nil), magicPNG...)
	p, first, idat, ended := 8, true, false, false
	for p < len(data) {
		if ended {
			if zeros(data[p:]) { // padding of 0 bytes: dropped
				break
			}
			return nil, ref(VerdictUnreadable, "png.trailing")
		}
		if p+12 > len(data) {
			return nil, ref(VerdictUnreadable, "png.layout")
		}
		n := binary.BigEndian.Uint32(data[p:])
		if uint64(n) > uint64(len(data)-p-12) {
			return nil, ref(VerdictUnreadable, "png.layout")
		}
		typ := string(data[p+4 : p+8])
		body := data[p+8 : p+8+int(n)]
		if binary.BigEndian.Uint32(data[p+8+int(n):]) != crc32.ChecksumIEEE(data[p+4:p+8+int(n)]) {
			return nil, ref(VerdictUnreadable, "png.crc")
		}
		if first {
			if typ != "IHDR" || n != 13 {
				return nil, ref(VerdictUnreadable, "png.layout")
			}
			w, h := binary.BigEndian.Uint32(body), binary.BigEndian.Uint32(body[4:])
			if w == 0 || h == 0 {
				return nil, ref(VerdictUnreadable, "png.layout")
			}
			if uint64(w)*uint64(h) > maxPixels {
				return nil, ref(VerdictUnreadable, "png.pixels")
			}
			first = false
		}
		switch typ {
		case "acTL", "fcTL", "fdAT":
			return nil, ref(VerdictUnreadable, "png.apng")
		case "IDAT":
			idat = true
		case "IEND":
			ended = true
		}
		if keep[typ] {
			out = append(out, data[p:p+12+int(n)]...)
		}
		p += 12 + int(n)
	}
	if first || !ended {
		return nil, ref(VerdictUnreadable, "png.layout")
	}
	if !idat {
		return nil, ref(VerdictUnreadable, "png.empty")
	}
	return out, nil
}

// --- JPEG (I2) ---

func stripJPEG(data []byte) ([]byte, *Refusal) {
	if !bytes.HasPrefix(data, magicJPG) {
		return nil, mismatch(data, "jpeg")
	}
	out := []byte{0xff, 0xd8}
	p := 2
	sawSOF, sawSOS := false, false
	for {
		for p < len(data) && data[p] == 0xff && p+1 < len(data) && data[p+1] == 0xff { // fill bytes
			p++
		}
		if p+2 > len(data) || data[p] != 0xff {
			return nil, ref(VerdictUnreadable, "jpeg.layout")
		}
		m := data[p+1]
		switch {
		case m == 0xd9: // EOI
			if p+2 != len(data) && !zeros(data[p+2:]) {
				return nil, ref(VerdictUnreadable, "jpeg.trailing")
			}
			if !sawSOF || !sawSOS {
				return nil, ref(VerdictUnreadable, "jpeg.layout")
			}
			return append(out, 0xff, 0xd9), nil
		case m == 0xd8, m == 0x01, (m >= 0xd0 && m <= 0xd7), m == 0x00:
			return nil, ref(VerdictUnreadable, "jpeg.layout") // no standalone markers outside entropy-coded data
		}
		if p+4 > len(data) {
			return nil, ref(VerdictUnreadable, "jpeg.layout")
		}
		n := int(binary.BigEndian.Uint16(data[p+2:]))
		if n < 2 || p+2+n > len(data) {
			return nil, ref(VerdictUnreadable, "jpeg.layout")
		}
		body := data[p+4 : p+2+n]
		segment := data[p : p+2+n]
		switch {
		case m == 0xdb, m == 0xc4, m == 0xdd: // DQT DHT DRI
			out = append(out, segment...)
		case m >= 0xc0 && m <= 0xcf && m != 0xc4 && m != 0xc8 && m != 0xcc: // SOFn
			if len(body) < 6 {
				return nil, ref(VerdictUnreadable, "jpeg.layout")
			}
			h, w := binary.BigEndian.Uint16(body[1:]), binary.BigEndian.Uint16(body[3:])
			if w == 0 || h == 0 || uint64(w)*uint64(h) > maxPixels {
				return nil, ref(VerdictUnreadable, "jpeg.pixels")
			}
			sawSOF = true
			out = append(out, segment...)
		case m == 0xe0 && len(body) >= 14 && string(body[:5]) == "JFIF\x00": // JFIF without its thumbnail
			j := append([]byte{0xff, 0xe0, 0, 16}, body[:12]...)
			j = append(j, 0, 0)
			out = append(out, j...)
		case m == 0xee && n == 14 && string(body[:5]) == "Adobe": // Adobe's fixed segment
			out = append(out, segment...)
		case m == 0xda: // SOS and the entropy-coded data after it
			sawSOS = true
			out = append(out, segment...)
			p += 2 + n
			q := p
			for q+1 < len(data) {
				if data[q] == 0xff && data[q+1] != 0x00 && !(data[q+1] >= 0xd0 && data[q+1] <= 0xd7) && data[q+1] != 0xff {
					break
				}
				q++
			}
			if q+1 >= len(data) {
				return nil, ref(VerdictUnreadable, "jpeg.layout")
			}
			out = append(out, data[p:q]...)
			p = q
			continue
		}
		p += 2 + n
	}
}

// --- PDF (F1, F3) ---

var (
	reStartxref  = regexp.MustCompile(`startxref\s+(\d+)\s*`)
	reXrefLine   = regexp.MustCompile(`(?m)(?:^|[\r\n])xref[\r\n ]`)
	reXrefStream = regexp.MustCompile(`/Type\s*/XRef\b`)
	reEncrypt    = regexp.MustCompile(`/Encrypt[^A-Za-z0-9_.#\-]`)
	rePrev       = regexp.MustCompile(`/Prev\s+(\d+)`)
	reXRefStm    = regexp.MustCompile(`/XRefStm\b`)
	reLinearized = regexp.MustCompile(`^\s*\d+\s+\d+\s+obj\s*<<[^>]*?/Linearized\b`)
	reLength     = regexp.MustCompile(`/L\s+(\d+)`)
	reSize       = regexp.MustCompile(`/Size\s+(\d+)`)
	reIndex      = regexp.MustCompile(`/Index\s*\[([^\]]*)\]`)
	reObjHead    = regexp.MustCompile(`^\s*\d+\s+\d+\s+obj\b`)
)

type xsec struct {
	off    int
	ranges [][2]int
	prev   int
	hasPrv bool
}

func checkPDF(data []byte) *Refusal {
	if !bytes.HasPrefix(data, magicPDF) {
		return mismatch(data, "pdf")
	}
	eof := bytes.LastIndex(data, []byte("%%EOF"))
	if eof < 0 {
		return ref(VerdictUnreadable, "pdf.eof")
	}
	if len(bytes.Trim(data[eof+5:], "\r\n")) != 0 {
		return ref(VerdictUnreadable, "pdf.trailing")
	}
	if reEncrypt.Match(data) {
		return ref(VerdictEncrypted, "pdf.encrypted")
	}
	if reXRefStm.Match(data) {
		return ref(VerdictUnreadable, "pdf.xref")
	}
	eofs := bytes.Count(data, []byte("%%EOF"))
	sections := len(reXrefLine.FindAll(data, -1)) + len(reXrefStream.FindAll(data, -1))
	head := data[:min(len(data), 1024)]
	if i := bytes.IndexByte(head, '\n'); i >= 0 {
		head = head[i+1:]
		if len(head) > 0 && head[0] == '%' { // the binary comment line
			if j := bytes.IndexByte(head, '\n'); j >= 0 {
				head = head[j+1:]
			}
		}
	}
	m := reStartxref.FindAllSubmatch(data, -1)
	if len(m) == 0 {
		return ref(VerdictUnreadable, "pdf.xref")
	}
	last := atoi(string(m[len(m)-1][1]))
	chain := walkXref(data, last)
	if reLinearized.Match(head) {
		// ISO 32000-1 Annex F: /L is the file length; two xref sections that define different objects; the first-page trailer's
		// /Prev leads to the main one and the last startxref to the first-page one; two %%EOF at most
		lm := reLength.FindSubmatch(head)
		switch {
		case lm == nil || atoi(string(lm[1])) != len(data),
			sections != 2 || eofs != 2 || len(chain) != 2,
			!chain[0].hasPrv || chain[0].prev != chain[1].off || chain[1].hasPrv || chain[0].off >= chain[1].off,
			overlaps(chain[0].ranges, chain[1].ranges):
			return ref(VerdictUnreadable, "pdf.linearized")
		}
		return nil
	}
	if sections != 1 || eofs != 1 || len(chain) != 1 || chain[0].hasPrv {
		return ref(VerdictUnreadable, "pdf.incremental")
	}
	return nil
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if n > 1<<40 {
			return -1
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func overlaps(a, b [][2]int) bool {
	for _, x := range a {
		for _, y := range b {
			if x[0] < y[0]+y[1] && y[0] < x[0]+x[1] {
				return true
			}
		}
	}
	return false
}

// walkXref follows /Prev from the section at off (at most four steps) and returns the sections it found.
func walkXref(data []byte, off int) []xsec {
	var out []xsec
	for i := 0; i < 4 && off >= 0 && off < len(data); i++ {
		s, ok := readXref(data, off)
		if !ok {
			return append(out, xsec{off: -1})
		}
		out = append(out, s)
		if !s.hasPrv {
			break
		}
		off = s.prev
	}
	return out
}

func readXref(data []byte, off int) (xsec, bool) {
	s := xsec{off: off}
	rest := data[off:]
	switch {
	case bytes.HasPrefix(rest, []byte("xref")):
		body := rest[4:]
		end := bytes.Index(body, []byte("startxref"))
		if end < 0 {
			return s, false
		}
		body = body[:end]
		tr := bytes.Index(body, []byte("trailer"))
		if tr < 0 {
			return s, false
		}
		fields := bytes.Fields(body[:tr])
		for i := 0; i+1 < len(fields); {
			first, count := atoi(string(fields[i])), atoi(string(fields[i+1]))
			if first < 0 || count < 0 || i+2+3*count > len(fields) {
				return s, false
			}
			s.ranges = append(s.ranges, [2]int{first, count})
			i += 2 + 3*count
		}
		if pm := rePrev.FindSubmatch(body[tr:]); pm != nil {
			s.prev, s.hasPrv = atoi(string(pm[1])), true
		}
		return s, true
	case reObjHead.Match(rest[:min(len(rest), 64)]):
		end := bytes.Index(rest, []byte("stream"))
		if end < 0 || end > 4096 {
			return s, false
		}
		dict := rest[:end]
		if !reXrefStream.Match(dict) {
			return s, false
		}
		if im := reIndex.FindSubmatch(dict); im != nil {
			f := bytes.Fields(im[1])
			for i := 0; i+1 < len(f); i += 2 {
				s.ranges = append(s.ranges, [2]int{atoi(string(f[i])), atoi(string(f[i+1]))})
			}
		} else if sm := reSize.FindSubmatch(dict); sm != nil {
			s.ranges = append(s.ranges, [2]int{0, atoi(string(sm[1]))})
		}
		if pm := rePrev.FindSubmatch(dict); pm != nil {
			s.prev, s.hasPrv = atoi(string(pm[1])), true
		}
		return s, true
	}
	return s, false
}

// --- OOXML (Z1-Z5, O1-O5) ---

var wantMain = map[string]string{
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml",
}

type zipEntry struct {
	name          string
	flags, method uint16
	csize, usize  uint32
	crc           uint32
	off           uint32
	attr          uint32
	creator       byte
	start, end    int // data of the entry, and the end of its record
}

// parseZip walks the whole file by its layout: a zip that two readers could read as two files is refused.
func parseZip(data []byte) ([]zipEntry, *Refusal) {
	n := len(data)
	if n < 22+30 {
		return nil, ref(VerdictUnreadable, "zip.layout")
	}
	e := data[n-22:]
	if binary.LittleEndian.Uint32(e) != 0x06054b50 || binary.LittleEndian.Uint16(e[20:]) != 0 {
		return nil, ref(VerdictUnreadable, "zip.eocd")
	}
	if binary.LittleEndian.Uint16(e[4:]) != 0 || binary.LittleEndian.Uint16(e[6:]) != 0 {
		return nil, ref(VerdictUnreadable, "zip.eocd")
	}
	count, total := int(binary.LittleEndian.Uint16(e[8:])), int(binary.LittleEndian.Uint16(e[10:]))
	cdSize, cdOff := binary.LittleEndian.Uint32(e[12:]), binary.LittleEndian.Uint32(e[16:])
	if count == 0xffff || total == 0xffff || cdOff == 0xffffffff || cdSize == 0xffffffff {
		return nil, ref(VerdictUnreadable, "zip.zip64")
	}
	if count != total {
		return nil, ref(VerdictUnreadable, "zip.eocd")
	}
	if count > maxEntries {
		return nil, ref(VerdictTooLarge, "zip.entries")
	}
	if int64(cdOff)+int64(cdSize) != int64(n-22) {
		return nil, ref(VerdictUnreadable, "zip.directory")
	}
	var ents []zipEntry
	seen := map[string]bool{}
	p := int(cdOff)
	for i := 0; i < count; i++ {
		if p+46 > n-22 || binary.LittleEndian.Uint32(data[p:]) != 0x02014b50 {
			return nil, ref(VerdictUnreadable, "zip.directory")
		}
		h := data[p : p+46]
		nl, xl, cl := int(binary.LittleEndian.Uint16(h[28:])), int(binary.LittleEndian.Uint16(h[30:])), int(binary.LittleEndian.Uint16(h[32:]))
		if p+46+nl+xl+cl > n-22 {
			return nil, ref(VerdictUnreadable, "zip.directory")
		}
		z := zipEntry{name: string(data[p+46 : p+46+nl]), creator: h[5], flags: binary.LittleEndian.Uint16(h[8:]), method: binary.LittleEndian.Uint16(h[10:]),
			crc: binary.LittleEndian.Uint32(h[16:]), csize: binary.LittleEndian.Uint32(h[20:]), usize: binary.LittleEndian.Uint32(h[24:]),
			attr: binary.LittleEndian.Uint32(h[38:]), off: binary.LittleEndian.Uint32(h[42:])}
		p += 46 + nl + xl + cl
		if z.csize == 0xffffffff || z.usize == 0xffffffff || z.off == 0xffffffff {
			return nil, ref(VerdictUnreadable, "zip.zip64")
		}
		if z.flags&0x2041 != 0 { // encrypted, strongly encrypted, masked headers
			return nil, ref(VerdictEncrypted, "zip.encrypted")
		}
		if z.method != 0 && z.method != 8 {
			return nil, ref(VerdictUnreadable, "zip.method")
		}
		if z.creator == 3 && (z.attr>>16)&0xf000 == 0xa000 {
			return nil, ref(VerdictUnreadable, "zip.symlink")
		}
		if z.name == "" || len(z.name) > maxNameBytes || !utf8.ValidString(z.name) || strings.ContainsAny(z.name, "\\\x00") || strings.HasPrefix(z.name, "/") ||
			strings.Contains("/"+z.name+"/", "/../") || strings.Contains("/"+z.name+"/", "/./") || (len(z.name) > 1 && z.name[1] == ':') {
			return nil, ref(VerdictUnreadable, "zip.name")
		}
		key := strings.ToLower(z.name)
		if seen[key] {
			return nil, ref(VerdictUnreadable, "zip.duplicate")
		}
		seen[key] = true
		ents = append(ents, z)
	}
	if p != n-22 {
		return nil, ref(VerdictUnreadable, "zip.directory")
	}
	// the records must follow one another from byte 0 to the central directory, with nothing between them
	byOff := make([]*zipEntry, len(ents))
	for i := range ents {
		byOff[i] = &ents[i]
	}
	for i := 1; i < len(byOff); i++ { // insertion sort by offset: entries are few
		for j := i; j > 0 && byOff[j].off < byOff[j-1].off; j-- {
			byOff[j], byOff[j-1] = byOff[j-1], byOff[j]
		}
	}
	next := 0
	for _, z := range byOff {
		if int(z.off) != next || next+30 > int(cdOff) {
			return nil, ref(VerdictUnreadable, "zip.gap")
		}
		l := data[next:]
		if binary.LittleEndian.Uint32(l) != 0x04034b50 {
			return nil, ref(VerdictUnreadable, "zip.header")
		}
		lf, lm := binary.LittleEndian.Uint16(l[6:]), binary.LittleEndian.Uint16(l[8:])
		nl, xl := int(binary.LittleEndian.Uint16(l[26:])), int(binary.LittleEndian.Uint16(l[28:]))
		if lf&0x2041 != 0 {
			return nil, ref(VerdictEncrypted, "zip.encrypted")
		}
		if lm != z.method || next+30+nl+xl > int(cdOff) || string(data[next+30:next+30+nl]) != z.name {
			return nil, ref(VerdictUnreadable, "zip.header")
		}
		if lf&0x8 == 0 && (binary.LittleEndian.Uint32(l[14:]) != z.crc || binary.LittleEndian.Uint32(l[18:]) != z.csize || binary.LittleEndian.Uint32(l[22:]) != z.usize) {
			return nil, ref(VerdictUnreadable, "zip.header")
		}
		z.start = next + 30 + nl + xl
		end := z.start + int(z.csize)
		if end > int(cdOff) {
			return nil, ref(VerdictUnreadable, "zip.gap")
		}
		if lf&0x8 != 0 { // a data descriptor, with or without its signature
			if end+4 <= int(cdOff) && binary.LittleEndian.Uint32(data[end:]) == 0x08074b50 {
				end += 4
			}
			end += 12
		}
		z.end = end
		next = end
	}
	if next != int(cdOff) {
		return nil, ref(VerdictUnreadable, "zip.gap")
	}
	return ents, nil
}

func isXMLName(n string) bool {
	l := strings.ToLower(n)
	return strings.HasSuffix(l, ".xml") || strings.HasSuffix(l, ".rels") || strings.HasSuffix(l, ".svg") || strings.HasSuffix(l, ".vml")
}

type part struct {
	name string
	head []byte
	size int
	data []byte // kept for the content types, relationships and embedded packages
	hits []string
}

// xmlFlags are the elements that make a package one that merges, loads a template or a frame, or talks DDE or OLE.
var xmlFlags = map[string]string{"mailmerge": "ooxml.datasource", "attachedtemplate": "ooxml.addin", "frameset": "ooxml.element", "ddelink": "ooxml.datasource", "olelink": "ooxml.datasource",
	"datamashup": "ooxml.datasource", "webextension": "ooxml.addin", "webextensionref": "ooxml.addin"}

// scanXML reads one XML part strictly, straight from the inflating stream: well formed, no DOCTYPE or ENTITY, no processing instruction but the
// declaration and two Office writes (mso-application, mso-contentType), UTF-8 or UTF-16, not deeper than xmlDepth. A UTF-16 part is turned into UTF-8 as
// it is read (utf16Reader), so that nothing of it is held and the ratio of the part is checked as the bytes come.
func scanXML(in io.Reader) (hits []string, r *Refusal) {
	br := bufio.NewReaderSize(in, 32<<10)
	head, _ := br.Peek(3)
	if bytes.HasPrefix(head, []byte("\xef\xbb\xbf")) {
		_, _ = br.Discard(3)
	}
	var rd io.Reader = br
	if len(head) >= 2 && ((head[0] == 0xff && head[1] == 0xfe) || (head[0] == 0xfe && head[1] == 0xff)) {
		rd = &utf16Reader{r: br, be: head[0] == 0xfe}
	}
	d := xml.NewDecoder(rd)
	d.Strict = true
	d.CharsetReader = func(label string, in io.Reader) (io.Reader, error) {
		if strings.EqualFold(label, "utf-16") {
			return in, nil
		}
		return nil, io.ErrUnexpectedEOF
	}
	depth, started, root := 0, false, false
	for {
		tok, err := d.Token()
		if err == io.EOF {
			if depth != 0 || !root {
				return nil, ref(VerdictUnreadable, "xml.malformed")
			}
			return hits, nil
		}
		if err != nil {
			if strings.Contains(err.Error(), "declared but Decoder.CharsetReader") || err == io.ErrUnexpectedEOF {
				return nil, ref(VerdictUnreadable, "xml.encoding")
			}
			return nil, ref(VerdictUnreadable, "xml.malformed")
		}
		switch t := tok.(type) {
		case xml.Directive:
			return nil, ref(VerdictUnreadable, "xml.doctype")
		case xml.ProcInst:
			if t.Target == "mso-application" || t.Target == "mso-contentType" { // what Office writes at the top of flat and SharePoint parts
				break
			}
			if t.Target != "xml" || started {
				return nil, ref(VerdictUnreadable, "xml.pi")
			}
		case xml.StartElement:
			depth++
			root = true
			if depth > xmlDepth {
				return nil, ref(VerdictUnreadable, "xml.depth")
			}
			if h, ok := xmlFlags[strings.ToLower(t.Name.Local)]; ok {
				hits = append(hits, h)
			}
		case xml.EndElement:
			depth--
		}
		started = true
	}
}

// scanVML checks what a legacy VML drawing (often not well formed XML) must not hold, textually.
func scanVML(b []byte) *Refusal {
	l := bytes.ToLower(b)
	if bytes.Contains(l, []byte("<!doctype")) || bytes.Contains(l, []byte("<!entity")) {
		return ref(VerdictUnreadable, "xml.doctype")
	}
	for p := 0; ; {
		i := bytes.Index(l[p:], []byte("<?"))
		if i < 0 {
			return nil
		}
		if !bytes.HasPrefix(l[p+i:], []byte("<?xml ")) && !bytes.HasPrefix(l[p+i:], []byte("<?xml?")) {
			return ref(VerdictUnreadable, "xml.pi")
		}
		p += i + 2
	}
}

type relation struct{ id, typ, target, mode string }

func parseRels(b []byte) ([]relation, bool) {
	d := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))))
	var out []relation
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return out, true
		}
		if err != nil {
			return nil, false
		}
		if s, ok := tok.(xml.StartElement); ok && s.Name.Local == "Relationship" {
			var r relation
			for _, a := range s.Attr {
				switch a.Name.Local {
				case "Id":
					r.id = a.Value
				case "Type":
					r.typ = a.Value
				case "Target":
					r.target = a.Value
				case "TargetMode":
					r.mode = a.Value
				}
			}
			out = append(out, r)
		}
	}
}

func parseTypes(b []byte) (defaults, overrides map[string]string, ok bool) {
	defaults, overrides = map[string]string{}, map[string]string{}
	d := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))))
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return defaults, overrides, true
		}
		if err != nil {
			return nil, nil, false
		}
		if s, isStart := tok.(xml.StartElement); isStart {
			var a1, a2 string
			for _, a := range s.Attr {
				switch a.Name.Local {
				case "Extension", "PartName":
					a1 = a.Value
				case "ContentType":
					a2 = a.Value
				}
			}
			switch s.Name.Local {
			case "Default":
				defaults[strings.ToLower(a1)] = a2
			case "Override":
				overrides[strings.ToLower(strings.TrimPrefix(a1, "/"))] = a2
			}
		}
	}
}

var reScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.\-]*:`)

// denyRel is the relationship types (their last path segment, lower case) that load, run or embed something.
var denyRel = map[string]string{
	"oleobject": "ooxml.embedding", "package": "ooxml.embedding", "control": "ooxml.activex", "activexcontrolbinary": "ooxml.activex", "afchunk": "ooxml.embedding",
	"subdocument": "ooxml.embedding", "frame": "ooxml.element", "attachedtemplate": "ooxml.addin", "mailmergesource": "ooxml.datasource", "mailmergeheadersource": "ooxml.datasource",
	"externallink": "ooxml.datasource", "externallinkpath": "ooxml.datasource", "connections": "ooxml.datasource", "querytable": "ooxml.datasource",
	"webextension": "ooxml.addin", "webextensiontaskpanes": "ooxml.addin", "vbaproject": "ooxml.macro", "vbaprojectsignature": "ooxml.macro", "macrosheet": "ooxml.macro",
	"dialogsheet": "ooxml.macro", "customui": "ooxml.macro", "oleobjectbinary": "ooxml.embedding",
}

// utf16Reader turns UTF-16 (after its byte order mark) into UTF-8 as a stream. A half of a surrogate pair at the end of one read waits for the next; one that
// has no other half, or a second half alone, is an error, as it is not text.
type utf16Reader struct {
	r   io.Reader
	be  bool
	odd []byte // a byte or three left over from the last read
	out []byte
	bom bool
	err error
	hi  rune
}

func (u *utf16Reader) Read(p []byte) (int, error) {
	for len(u.out) == 0 {
		if u.err != nil {
			return 0, u.err
		}
		buf := make([]byte, 16<<10)
		n, err := u.r.Read(buf)
		u.err = err
		in := append(u.odd, buf[:n]...)
		u.odd = nil
		if !u.bom && len(in) >= 2 { // the byte order mark
			in, u.bom = in[2:], true
		}
		if len(in)%2 == 1 {
			u.odd = append([]byte(nil), in[len(in)-1])
			in = in[:len(in)-1]
		}
		var out []byte
		for i := 0; i+1 < len(in); i += 2 {
			var c rune
			if u.be {
				c = rune(binary.BigEndian.Uint16(in[i:]))
			} else {
				c = rune(binary.LittleEndian.Uint16(in[i:]))
			}
			switch {
			case u.hi != 0 && c >= 0xdc00 && c < 0xe000:
				out = utf8.AppendRune(out, 0x10000+(u.hi-0xd800)<<10+(c-0xdc00))
				u.hi = 0
			case u.hi != 0:
				return 0, errUTF16
			case c >= 0xd800 && c < 0xdc00:
				u.hi = c
			case c >= 0xdc00 && c < 0xe000:
				return 0, errUTF16
			default:
				out = utf8.AppendRune(out, c)
			}
		}
		u.out = out
		if u.err == io.EOF && (u.hi != 0 || len(u.odd) != 0) {
			return 0, errUTF16
		}
	}
	n := copy(p, u.out)
	u.out = u.out[n:]
	return n, nil
}

var errUTF16 = errors.New("not UTF-16 text")

// partReader counts, limits and checksums what a part inflates to, and keeps its first bytes (and all of them when asked).
type partReader struct {
	r        io.Reader
	h        hash.Hash32
	got, lim int64
	csize    int64 // the part's size in the zip: its ratio is checked as it is read
	ratio    bool
	head     []byte
	buf      *bytes.Buffer
	over     bool
}

func (p *partReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.got += int64(n)
		if p.got > p.lim {
			p.over = true
			return 0, errPartLimit
		}
		if p.csize > 0 && p.got > 1<<20 && p.got/p.csize > maxRatio {
			p.over, p.ratio = true, true
			return 0, errPartLimit
		}
		p.h.Write(b[:n])
		if len(p.head) < 64 {
			p.head = append(p.head, b[:min(n, 64-len(p.head))]...)
		}
		if p.buf != nil {
			p.buf.Write(b[:n])
		}
	}
	return n, err
}

var errPartLimit = errors.New("part limit")

// keptMax bounds what one check keeps in memory of a package: the content types, the relationships, and embedded workbooks.
const keptMax = 48 << 20

func isEmbeddedWorkbook(l string) bool {
	return strings.HasSuffix(l, ".xlsx") && (strings.Contains(l, "/embeddings/") || strings.HasPrefix(l, "embeddings/"))
}

// checkOOXML reads the package entry by entry, each one inflating through its checks as a stream: nothing of a part is kept but the few things the
// package-level rules need (content types, relationships, an embedded workbook), within keptMax.
func checkOOXML(ext string, data []byte, depth int) *Refusal {
	if !bytes.HasPrefix(data, magicZip) {
		return mismatch(data, "zip")
	}
	ents, r := parseZip(data)
	if r != nil {
		return r
	}
	var parts []*part
	byName := map[string]*part{}
	var totalRead, kept int64
	for _, z := range ents {
		raw := data[z.start : z.start+int(z.csize)]
		var rd io.Reader = bytes.NewReader(raw)
		if z.method == 8 {
			rd = flate.NewReader(rd)
		}
		lim := limits.part
		if limits.total-totalRead < lim {
			lim = limits.total - totalRead
		}
		l := strings.ToLower(z.name)
		isXML, isDir := isXMLName(z.name), strings.HasSuffix(z.name, "/")
		isVML := strings.HasSuffix(l, ".vml")
		keep := strings.HasSuffix(l, ".rels") || l == "[content_types].xml" || isEmbeddedWorkbook(l) || isVML
		pr := &partReader{r: rd, h: crc32.NewIEEE(), lim: lim, csize: int64(z.csize)}
		if keep {
			pr.buf = &bytes.Buffer{}
		}
		p := &part{name: z.name}
		switch {
		case isXML && !isVML && !isDir:
			hits, r := scanXML(pr)
			if r != nil && !pr.over {
				return r
			}
			p.hits = hits
		}
		_, err := io.Copy(io.Discard, pr) // the rest of the part, for its size and checksum
		if pr.over {
			if pr.ratio {
				return ref(VerdictTooLarge, "zip.ratio")
			}
			if pr.got > limits.part {
				return ref(VerdictTooLarge, "zip.part_size")
			}
			return ref(VerdictTooLarge, "zip.total_size")
		}
		if err != nil {
			return ref(VerdictUnreadable, "zip.inflate")
		}
		got := pr.got
		totalRead += got
		if isDir && got != 0 {
			return ref(VerdictUnreadable, "zip.layout")
		}
		if got != int64(z.usize) {
			if got > int64(z.usize) {
				return ref(VerdictTooLarge, "zip.size")
			}
			return ref(VerdictUnreadable, "zip.size")
		}
		if pr.h.Sum32() != z.crc {
			return ref(VerdictUnreadable, "zip.crc")
		}
		if z.csize > 0 && got > 1<<20 && got/int64(z.csize) > maxRatio {
			return ref(VerdictTooLarge, "zip.ratio")
		}
		if isDir {
			continue
		}
		p.head, p.size = pr.head, int(got)
		if isVML {
			if kept += got; kept > keptMax {
				return ref(VerdictTooLarge, "zip.total_size")
			}
			if kr := scanVML(pr.buf.Bytes()); kr != nil {
				return kr
			}
		} else if pr.buf != nil {
			if kept += got; kept > keptMax {
				return ref(VerdictTooLarge, "zip.total_size")
			}
			p.data = pr.buf.Bytes()
		}
		parts = append(parts, p)
		byName[l] = p
	}
	return checkPackage(ext, parts, byName, depth)
}

func partRelsOwner(rels string) string { // word/charts/_rels/chart1.xml.rels -> word/charts/chart1.xml
	dir, base := path.Split(rels)
	dir = strings.TrimSuffix(dir, "_rels/")
	if dir == "_rels" || rels == "_rels/.rels" {
		return ""
	}
	return dir + strings.TrimSuffix(base, ".rels")
}

func resolve(owner, target string) string {
	if strings.HasPrefix(target, "/") {
		return strings.TrimPrefix(path.Clean(target), "/")
	}
	return path.Clean(path.Join(path.Dir(owner), target))
}

func checkPackage(ext string, parts []*part, byName map[string]*part, depth int) *Refusal {
	ct := byName["[content_types].xml"]
	if ct == nil || byName["_rels/.rels"] == nil {
		return ref(VerdictUnreadable, "ooxml.no_content_types")
	}
	defaults, overrides, ok := parseTypes(ct.data)
	if !ok {
		return ref(VerdictUnreadable, "ooxml.no_content_types")
	}
	typeOf := func(name string) string {
		l := strings.ToLower(name)
		if t, ok := overrides[l]; ok {
			return t
		}
		return defaults[strings.TrimPrefix(path.Ext(l), ".")]
	}
	// the main part and its type (Z4)
	rootRels, ok := parseRels(byName["_rels/.rels"].data)
	if !ok {
		return ref(VerdictUnreadable, "ooxml.rels")
	}
	mainPart := ""
	for _, r := range rootRels {
		if strings.HasSuffix(r.typ, "/officeDocument") && r.mode != "External" {
			mainPart = resolve("x", r.target)
		}
	}
	if mainPart == "" || byName[strings.ToLower(mainPart)] == nil {
		return ref(VerdictUnreadable, "ooxml.no_main")
	}
	if typeOf(mainPart) != wantMain[ext] {
		return ref(VerdictNotAllowed, "ooxml.main_type")
	}
	for _, p := range parts {
		l := strings.ToLower(p.name)
		for _, h := range p.hits {
			return ref(VerdictActive, h)
		}
		if t := strings.ToLower(typeOf(p.name)); strings.Contains(t, "macroenabled") || strings.Contains(t, "vbaproject") || strings.Contains(t, "ms-office.vba") {
			return ref(VerdictActive, "ooxml.macro")
		}
		switch {
		case strings.Contains(l, "vbaproject") || strings.Contains(l, "vbadata") || strings.Contains(l, "keymapcustomizations") || strings.Contains(l, "attachedtoolbars") ||
			strings.HasPrefix(l, "customui/") || strings.Contains(l, "/customui/") || strings.Contains(l, "/macrosheets/") || strings.Contains(l, "/dialogsheets/"):
			return ref(VerdictActive, "ooxml.macro")
		case strings.Contains(l, "/activex/") || strings.HasPrefix(l, "activex/"):
			return ref(VerdictActive, "ooxml.activex")
		case strings.Contains(l, "/webextensions/") || strings.HasPrefix(l, "webextensions/"):
			return ref(VerdictActive, "ooxml.addin")
		case strings.Contains(l, "/externallinks/") || strings.HasPrefix(l, "xl/connections.") || strings.Contains(l, "/querytables/") || strings.HasPrefix(l, "xl/model/") || strings.Contains(l, "/model/item"):
			return ref(VerdictActive, "ooxml.datasource")
		}
		if r, emb := checkMediaPart(p, l, typeOf(p.name)); r != nil {
			return r
		} else if emb {
			continue // an embedding: allowed only as a chart's workbook, checked below
		}
	}
	// the relationships (O2, O3, O4)
	for _, p := range parts {
		if !strings.HasSuffix(strings.ToLower(p.name), ".rels") {
			continue
		}
		rels, ok := parseRels(p.data)
		if !ok {
			return ref(VerdictUnreadable, "ooxml.rels")
		}
		owner := partRelsOwner(p.name)
		for _, r := range rels {
			seg := strings.ToLower(r.typ[strings.LastIndexByte(r.typ, '/')+1:])
			ext2 := strings.HasPrefix(strings.ToLower(r.mode), "external")
			if why, bad := denyRel[seg]; bad {
				chart := seg == "package" && !ext2 && strings.Contains(strings.ToLower(owner), "/charts/") && strings.HasPrefix(strings.ToLower(resolve(owner, r.target)), strings.ToLower(path.Dir(path.Dir(owner)))+"/embeddings/")
				if chart && strings.HasSuffix(strings.ToLower(r.target), ".xlsx") {
					emb := byName[strings.ToLower(resolve(owner, r.target))]
					if emb == nil {
						return ref(VerdictUnreadable, "ooxml.rels")
					}
					if depth >= 1 {
						return ref(VerdictActive, "ooxml.nested")
					}
					if rr := checkOOXML(".xlsx", emb.data, depth+1); rr != nil {
						return rr
					}
					continue
				}
				return ref(VerdictActive, why)
			}
			if ext2 {
				if seg != "hyperlink" {
					return ref(VerdictActive, "ooxml.rel.external")
				}
				u := strings.ToLower(strings.TrimSpace(r.target))
				if strings.HasPrefix(u, "#") { // a place in this very document
					continue
				}
				if !(strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "mailto:")) {
					return ref(VerdictActive, "ooxml.rel.external")
				}
				continue
			}
			t := strings.TrimSpace(r.target)
			if reScheme.MatchString(t) || strings.HasPrefix(t, "\\\\") || strings.HasPrefix(t, "//") || strings.Contains(t, "\\") {
				return ref(VerdictActive, "ooxml.rel.absolute")
			}
		}
	}
	// an embedding nobody asked for by a chart relationship
	for _, p := range parts {
		l := strings.ToLower(p.name)
		if strings.Contains(l, "/embeddings/") || strings.HasPrefix(l, "embeddings/") {
			if !referencedAsChartWorkbook(parts, p.name) {
				return ref(VerdictActive, "ooxml.embedding")
			}
		}
	}
	return nil
}

func referencedAsChartWorkbook(parts []*part, name string) bool {
	for _, p := range parts {
		if !strings.HasSuffix(strings.ToLower(p.name), ".rels") {
			continue
		}
		owner := partRelsOwner(p.name)
		rels, _ := parseRels(p.data)
		for _, r := range rels {
			if strings.HasSuffix(strings.ToLower(r.typ), "/package") && strings.Contains(strings.ToLower(owner), "/charts/") && strings.EqualFold(resolve(owner, r.target), name) && strings.HasSuffix(strings.ToLower(name), ".xlsx") {
				return true
			}
		}
	}
	return false
}

// xmlType says whether a content type is one of XML parts.
func xmlType(ct string) bool {
	t := strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]))
	return strings.HasSuffix(t, "+xml") || t == "application/xml" || t == "text/xml" || t == "application/vnd.openxmlformats-officedocument.vmldrawing"
}

// checkMediaPart is O5, and the dispatch of every part by its content type and not by its path (v2 appendix 3, 1): a part whose type does not say
// what its name says is refused, an XML part has an XML type, and a part that is not XML is one of a short list whose bytes are what its type says.
func checkMediaPart(p *part, l, ct string) (r *Refusal, embedded bool) {
	lct := strings.ToLower(ct)
	ext0 := path.Ext(l)
	// the one table of names and types (parttypes.go): a part is what its name and its type together say, and both say the same
	if types, ok := PartExtTypes[ext0]; ok {
		found := false
		for _, t := range types {
			found = found || t == lct
		}
		if !found {
			return ref(VerdictActive, "ooxml.content_type"), false
		}
	}
	if only, ok := TypeOnlyExt[lct]; ok && ext0 != only {
		return ref(VerdictActive, "ooxml.content_type"), false
	}
	if ext0 == ".rels" && !strings.HasPrefix(l, "_rels/") && !strings.Contains(l, "/_rels/") {
		return ref(VerdictActive, "ooxml.content_type"), false
	}
	if isXMLName(l) {
		if !xmlType(ct) {
			return ref(VerdictActive, "ooxml.content_type"), false
		}
		return nil, false
	}
	if strings.Contains(l, "/embeddings/") || strings.HasPrefix(l, "embeddings/") {
		return nil, true
	}
	switch ext := path.Ext(l); {
	case ext == ".png":
		if !bytes.HasPrefix(p.head, magicPNG) {
			return ref(VerdictActive, "ooxml.media.sniff"), false
		}
		if lct != "image/png" {
			return ref(VerdictActive, "ooxml.content_type"), false
		}
	case ext == ".jpg" || ext == ".jpeg":
		if !bytes.HasPrefix(p.head, magicJPG) {
			return ref(VerdictActive, "ooxml.media.sniff"), false
		}
		if lct != "image/jpeg" {
			return ref(VerdictActive, "ooxml.content_type"), false
		}
	case ext == ".odttf" || ext == ".fntdata": // their type is held to by the table above
	case ext == ".ttf" || ext == ".otf" || ext == ".ttc": // an embedded font, by its bytes
		h := p.head
		if !(bytes.HasPrefix(h, []byte{0, 1, 0, 0}) || bytes.HasPrefix(h, []byte("OTTO")) || bytes.HasPrefix(h, []byte("true")) || bytes.HasPrefix(h, []byte("ttcf"))) {
			return ref(VerdictActive, "ooxml.media.sniff"), false
		}
	case ext == ".bin" && strings.Contains(l, "printersettings"):
		// printer settings are a device structure: the type says so, and it is not any file format or XML in disguise
		h := bytes.TrimLeft(p.head, " \t\r\n")
		if !strings.Contains(lct, "printersettings") || kindOf(p.head) != "" || bytes.HasPrefix(h, []byte("<")) || bytes.HasPrefix(h, []byte("\xef\xbb\xbf<")) {
			return ref(VerdictActive, "ooxml.content_type"), false
		}
		if p.size > 64<<10 {
			return ref(VerdictActive, "ooxml.printer_size"), false
		}
	case ext == ".emf" || ext == ".wmf" || ext == ".gif" || ext == ".tif" || ext == ".tiff" || ext == ".bmp" || ext == ".wdp" || ext == ".mp4" || ext == ".mp3" || ext == ".wav" || ext == ".m4a" || ext == ".mov" || ext == ".avi" || ext == ".wmv" || ext == ".webp":
		return ref(VerdictActive, "ooxml.media.type"), false
	default:
		return ref(VerdictActive, "ooxml.part.unknown"), false
	}
	return nil, false
}
