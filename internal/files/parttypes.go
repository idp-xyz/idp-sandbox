package files

// The one table of which extension may carry which content type, and which content types may be carried by one extension only (delivered-files-design-v2.md
// appendix 4, 1). The Python extractor keeps a copy (PART_TYPES in deploy/filecheck/filecheck); a test says the two are the same. A part whose name and type do
// not correspond is refused by both sides, and neither skips a part by its name.

const (
	TypeRels     = "application/vnd.openxmlformats-package.relationships+xml"
	TypeVML      = "application/vnd.openxmlformats-officedocument.vmldrawing"
	TypeObfFont  = "application/vnd.openxmlformats-officedocument.obfuscatedfont"
	TypeFontData = "application/x-fontdata"
)

// PartExtTypes: an extension in the table has exactly these content types (lower case).
var PartExtTypes = map[string][]string{
	".rels":    {TypeRels},
	".vml":     {TypeVML},
	".odttf":   {TypeObfFont},
	".fntdata": {TypeFontData},
	".png":     {"image/png", "image/x-png"},
	".jpg":     {"image/jpeg", "image/jpg", "image/pjpeg"},
	".jpeg":    {"image/jpeg", "image/jpg", "image/pjpeg"},
}

// TypeOnlyExt: a content type in the table is carried by this extension only (a relationships type on a header, a VML type on a worksheet, are refused),
// and a .rels part only sits in a _rels directory.
var TypeOnlyExt = map[string]string{
	TypeRels:     ".rels",
	TypeVML:      ".vml",
	TypeObfFont:  ".odttf",
	TypeFontData: ".fntdata",
}
