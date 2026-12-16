package files

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"strings"
	"testing"
)

// pngChunk writes one chunk with a correct CRC.
func pngChunk(typ string, data []byte) []byte {
	var b bytes.Buffer
	_ = binary.Write(&b, binary.BigEndian, uint32(len(data)))
	b.WriteString(typ)
	b.Write(data)
	_ = binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE(append([]byte(typ), data...)))
	return b.Bytes()
}

func ihdr(w, h uint32) []byte {
	d := make([]byte, 13)
	binary.BigEndian.PutUint32(d[0:], w)
	binary.BigEndian.PutUint32(d[4:], h)
	d[8], d[9] = 8, 2
	return pngChunk("IHDR", d)
}

func idat() []byte {
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	_, _ = zw.Write([]byte{0, 1, 2, 3})
	_ = zw.Close()
	return pngChunk("IDAT", z.Bytes())
}

const pngSig = "\x89PNG\r\n\x1a\n"

func pngOf(chunks ...[]byte) []byte { return append([]byte(pngSig), bytes.Join(chunks, nil)...) }

func chunkTypes(png []byte) []string {
	var out []string
	for p := 8; p+8 <= len(png); {
		n := int(binary.BigEndian.Uint32(png[p:]))
		out = append(out, string(png[p+4:p+8]))
		p += 12 + n
	}
	return out
}

func seg(marker byte, payload []byte) []byte {
	b := []byte{0xff, marker, 0, 0}
	binary.BigEndian.PutUint16(b[2:], uint16(len(payload)+2))
	return append(b, payload...)
}

func sof(w, h uint16) []byte {
	p := []byte{8, 0, 0, 0, 0, 1, 1, 0x11, 0}
	binary.BigEndian.PutUint16(p[1:], h)
	binary.BigEndian.PutUint16(p[3:], w)
	return seg(0xc0, p)
}

// jfif is a JFIF APP0 with a 2x1 thumbnail of 6 bytes when thumb is set.
func jfif(thumb bool) []byte {
	p := []byte("JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00")
	if thumb {
		p[12], p[13] = 2, 1
		p = append(p, 1, 2, 3, 4, 5, 6)
	}
	return seg(0xe0, p)
}

func jpegOf(parts ...[]byte) []byte {
	b := []byte{0xff, 0xd8}
	b = append(b, bytes.Join(parts, nil)...)
	return b
}

var jpegScan = append(seg(0xda, []byte{1, 1, 0, 0, 0x3f, 0}), 0x12, 0x34, 0xff, 0x00, 0x56, 0xff, 0xd9)

func jpegCore(extra ...[]byte) []byte {
	parts := append([][]byte{jfif(false)}, extra...)
	parts = append(parts, seg(0xdb, append([]byte{0}, bytes.Repeat([]byte{1}, 64)...)), sof(8, 8), jpegScan)
	return jpegOf(parts...)
}

func segTypes(j []byte) []byte {
	var out []byte
	for p := 2; p+1 < len(j); {
		if j[p] != 0xff {
			p++
			continue
		}
		m := j[p+1]
		out = append(out, m)
		if m == 0xd9 {
			break
		}
		if m == 0xda {
			p += 2 + int(binary.BigEndian.Uint16(j[p+2:]))
			for p+1 < len(j) && !(j[p] == 0xff && j[p+1] != 0 && j[p+1] != 0xff && !(j[p+1] >= 0xd0 && j[p+1] <= 0xd7)) {
				p++
			}
			continue
		}
		p += 2 + int(binary.BigEndian.Uint16(j[p+2:]))
	}
	return out
}

// minimalPDF is a one-revision PDF with a classic xref table.
func minimalPDF(extraTrailer string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offs := []int{}
	obj := func(s string) { offs = append(offs, b.Len()); b.WriteString(s) }
	obj("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	obj("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	obj("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] >>\nendobj\n")
	x := b.Len()
	b.WriteString(fmt.Sprintf("xref\n0 4\n0000000000 65535 f \n"))
	for _, o := range offs {
		b.WriteString(fmt.Sprintf("%010d 00000 n \n", o))
	}
	b.WriteString(fmt.Sprintf("trailer\n<< /Size 4 /Root 1 0 R %s>>\nstartxref\n%d\n%%%%EOF\n", extraTrailer, x))
	return b.Bytes()
}

// incrementalPDF appends a second revision to a minimal PDF.
func incrementalPDF() []byte {
	base := minimalPDF("")
	prev := bytes.LastIndex(base, []byte("xref\n0 4"))
	var b bytes.Buffer
	b.Write(base)
	o := b.Len()
	b.WriteString("4 0 obj\n<< /Type /Annot >>\nendobj\n")
	x := b.Len()
	b.WriteString(fmt.Sprintf("xref\n4 1\n%010d 00000 n \ntrailer\n<< /Size 5 /Root 1 0 R /Prev %d >>\nstartxref\n%d\n%%%%EOF\n", o, prev, x))
	return b.Bytes()
}

// linearizedPDF builds a PDF that satisfies the four conditions of ISO 32000-1 Annex F; the breaks say what to forge.
type linBreak struct {
	wrongL        bool // /L is not the file length
	thirdXref     bool // a third xref section
	wrongPrev     bool // the first-page trailer's /Prev points elsewhere
	thirdEOF      bool // a third %%EOF
	overlap       bool // both sections define the same objects
	lastStartxref bool // the final startxref points at the main section
}

func linearizedPDF(br linBreak) []byte {
	pad := func(n int) string { return fmt.Sprintf("%010d", n) }
	// layout: header, linearization dict (object 4), first-page xref (objects 4..6), first-page objects 5 6, main objects 1 2 3, main xref (0..3)
	build := func(L, prev, mainOff, firstOff int) []byte {
		var b bytes.Buffer
		b.WriteString("%PDF-1.4\n")
		o4 := b.Len()
		b.WriteString(fmt.Sprintf("4 0 obj\n<< /Linearized 1 /L %07d /H [0 0] /O 5 /E 0 /N 1 /T %07d >>\nendobj\n", L, mainOff))
		fx := b.Len()
		first := 4
		if br.overlap {
			first = 1
		}
		cnt := 3
		if br.overlap {
			cnt = 6
		}
		b.WriteString(fmt.Sprintf("xref\n%d %d\n", first, cnt))
		for i := 0; i < cnt; i++ {
			b.WriteString(pad(o4) + " 00000 n \n")
		}
		b.WriteString(fmt.Sprintf("trailer\n<< /Size 7 /Root 1 0 R /Prev %07d >>\nstartxref\n0\n%%%%EOF\n", prev))
		_ = fx
		b.WriteString("5 0 obj\n<< /Type /Page >>\nendobj\n6 0 obj\n<< >>\nendobj\n")
		b.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n2 0 obj\n<< /Type /Pages >>\nendobj\n3 0 obj\n<< >>\nendobj\n")
		mx := b.Len()
		b.WriteString("xref\n0 4\n0000000000 65535 f \n" + pad(0) + " 00000 n \n" + pad(0) + " 00000 n \n" + pad(0) + " 00000 n \n")
		b.WriteString("trailer\n<< /Size 4 >>\n")
		if br.thirdXref {
			b.WriteString("xref\n9 1\n" + pad(0) + " 00000 n \ntrailer\n<< /Size 10 /Prev " + fmt.Sprintf("%07d", mx) + " >>\n")
		}
		start := firstOff
		if br.lastStartxref {
			start = mx
		}
		b.WriteString(fmt.Sprintf("startxref\n%07d\n%%%%EOF\n", start))
		if br.thirdEOF {
			b.WriteString("%%EOF\n")
		}
		_ = mx
		return b.Bytes()
	}
	// first pass for offsets (they do not depend on L's digits as long as the number has the same width)
	first := build(1000000, 1000000, 1000000, 1000000)
	fx := bytes.Index(first, []byte("xref\n"))
	mx := bytes.LastIndex(first, []byte("xref\n0 4"))
	if br.thirdXref {
		mx = bytes.Index(first, []byte("xref\n0 4"))
	}
	L := len(first)
	prev := mx
	if br.wrongPrev {
		prev = mx + 7
	}
	if br.wrongL {
		L = L + 3
	}
	out := build(padNum(L), padNum(prev), padNum(mx), padNum(fx))
	return out
}

// padNum keeps every number in the builder seven digits wide so that offsets do not shift between passes.
func padNum(n int) int { return n }

func hasPrefix(s, p string) bool { return strings.HasPrefix(s, p) }

func ensure(t *testing.T, ok bool, f string, a ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(f, a...)
	}
}
