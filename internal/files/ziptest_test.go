package files

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"hash/crc32"
	"testing"
)

// zent is one zip entry with every field a test may bend. A zero value is a normal deflated entry.
type zent struct {
	name     string
	data     []byte
	store    bool   // method 0
	method   uint16 // overrides when non-zero
	flags    uint16
	centName string // the name in the central directory when it differs
	attr     uint32 // external attributes
	creator  uint8  // version made by, high byte (3 = unix)
	crc      *uint32
	usize    *uint32 // a lie about the size, in both headers
	extra    []byte
	gapAfter []byte // bytes between this entry and the next one
	offset   *uint32
}

type zopt struct {
	prefix    []byte
	comment   []byte
	trailing  []byte // after the EOCD
	beforeCD  []byte // between the last entry and the central directory
	noEOCDCnt bool
}

func zipOf(entries []zent, o zopt) []byte {
	var out bytes.Buffer
	out.Write(o.prefix)
	type rec struct {
		e          zent
		off        uint32
		csize      uint32
		crc        uint32
		usize      uint32
		method     uint16
		storedName string
	}
	var recs []rec
	for _, e := range entries {
		var comp []byte
		method := uint16(8)
		if e.store {
			method = 0
		}
		if e.method != 0 {
			method = e.method
		}
		if method == 8 {
			var b bytes.Buffer
			fw, _ := flate.NewWriter(&b, flate.DefaultCompression)
			_, _ = fw.Write(e.data)
			_ = fw.Close()
			comp = b.Bytes()
		} else {
			comp = e.data
		}
		crc := crc32.ChecksumIEEE(e.data)
		if e.crc != nil {
			crc = *e.crc
		}
		us := uint32(len(e.data))
		if e.usize != nil {
			us = *e.usize
		}
		off := uint32(out.Len())
		if e.offset != nil {
			off = *e.offset
		}
		var h [30]byte
		binary.LittleEndian.PutUint32(h[0:], 0x04034b50)
		binary.LittleEndian.PutUint16(h[4:], 20)
		binary.LittleEndian.PutUint16(h[6:], e.flags)
		binary.LittleEndian.PutUint16(h[8:], method)
		binary.LittleEndian.PutUint32(h[14:], crc)
		binary.LittleEndian.PutUint32(h[18:], uint32(len(comp)))
		binary.LittleEndian.PutUint32(h[22:], us)
		binary.LittleEndian.PutUint16(h[26:], uint16(len(e.name)))
		binary.LittleEndian.PutUint16(h[28:], uint16(len(e.extra)))
		out.Write(h[:])
		out.WriteString(e.name)
		out.Write(e.extra)
		out.Write(comp)
		out.Write(e.gapAfter)
		cn := e.name
		if e.centName != "" {
			cn = e.centName
		}
		recs = append(recs, rec{e, off, uint32(len(comp)), crc, us, method, cn})
	}
	out.Write(o.beforeCD)
	cdStart := out.Len()
	for _, r := range recs {
		var h [46]byte
		binary.LittleEndian.PutUint32(h[0:], 0x02014b50)
		binary.LittleEndian.PutUint16(h[4:], 20|uint16(r.e.creator)<<8)
		binary.LittleEndian.PutUint16(h[6:], 20)
		binary.LittleEndian.PutUint16(h[8:], r.e.flags)
		binary.LittleEndian.PutUint16(h[10:], r.method)
		binary.LittleEndian.PutUint32(h[16:], r.crc)
		binary.LittleEndian.PutUint32(h[20:], r.csize)
		binary.LittleEndian.PutUint32(h[24:], r.usize)
		binary.LittleEndian.PutUint16(h[28:], uint16(len(r.storedName)))
		binary.LittleEndian.PutUint16(h[30:], uint16(len(r.e.extra)))
		binary.LittleEndian.PutUint32(h[38:], r.e.attr)
		binary.LittleEndian.PutUint32(h[42:], r.off)
		out.Write(h[:])
		out.WriteString(r.storedName)
		out.Write(r.e.extra)
	}
	cdSize := out.Len() - cdStart
	var h [22]byte
	binary.LittleEndian.PutUint32(h[0:], 0x06054b50)
	binary.LittleEndian.PutUint16(h[8:], uint16(len(recs)))
	binary.LittleEndian.PutUint16(h[10:], uint16(len(recs)))
	binary.LittleEndian.PutUint32(h[12:], uint32(cdSize))
	binary.LittleEndian.PutUint32(h[16:], uint32(cdStart))
	binary.LittleEndian.PutUint16(h[20:], uint16(len(o.comment)))
	out.Write(h[:])
	out.Write(o.comment)
	out.Write(o.trailing)
	return out.Bytes()
}

const (
	ctDocx = "application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"
	ctXlsx = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"
	ctPptx = "application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"
)

const xmlDecl = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n"

// pkg is the skeleton of a package: its main part, its content types and its relationships, plus any extra parts.
type pkg struct {
	kind  string // docx xlsx pptx
	main  string // the main part's content type; default by kind
	body  string
	extra []zent
	rels  string // extra relationships of the package root
	ctXML string // extra <Override>/<Default> elements
}

func (p pkg) entries() []zent {
	mainPart, ct := "word/document.xml", ctDocx
	switch p.kind {
	case "xlsx":
		mainPart, ct = "xl/workbook.xml", ctXlsx
	case "pptx":
		mainPart, ct = "ppt/presentation.xml", ctPptx
	}
	if p.main != "" {
		ct = p.main
	}
	body := p.body
	if body == "" {
		switch p.kind {
		case "xlsx":
			body = `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheets><sheet name="S" sheetId="1"/></sheets></workbook>`
		case "pptx":
			body = `<p:presentation xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"/>`
		default:
			body = `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>hello</w:t></w:r></w:p></w:body></w:document>`
		}
	}
	types := xmlDecl + `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
		`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
		`<Default Extension="xml" ContentType="application/xml"/>` +
		`<Default Extension="png" ContentType="image/png"/><Default Extension="jpeg" ContentType="image/jpeg"/><Default Extension="jpg" ContentType="image/jpeg"/>` +
		`<Override PartName="/` + mainPart + `" ContentType="` + ct + `"/>` + p.ctXML + `</Types>`
	rels := xmlDecl + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="` + mainPart + `"/>` + p.rels + `</Relationships>`
	es := []zent{{name: "[Content_Types].xml", data: []byte(types)}, {name: "_rels/.rels", data: []byte(rels)}, {name: mainPart, data: []byte(xmlDecl + body)}}
	return append(es, p.extra...)
}

func (p pkg) bytes() []byte { return zipOf(p.entries(), zopt{}) }

func mustOK(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	out, r := CheckDelivery(name, data)
	if r != nil {
		t.Fatalf("%s was refused: %v", name, r)
	}
	return out
}

func mustRefuse(t *testing.T, name string, data []byte, verdict string) *Refusal {
	t.Helper()
	_, r := CheckDelivery(name, data)
	if r == nil {
		t.Fatalf("%s was accepted, want %s", name, verdict)
	}
	if verdict != "" && r.Verdict != verdict {
		t.Fatalf("%s: verdict %s (%s), want %s", name, r.Verdict, r.Detail, verdict)
	}
	return r
}
