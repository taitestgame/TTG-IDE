// TỆP: internal/capabilities/tools/fs/file_io.go
// MỤC ĐÍCH: Thực thi đọc (read_file, view_file), ghi (write_file, write_to_file, send_file) và chỉnh sửa tệp (edit_file, multi_replace_file_content).

package fs

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"ttgide/internal/capabilities"
)

func sanitizeFSSessionBucket(sessionID string) string {
	return capabilities.SessionWorkspaceBucket(sessionID)
}

func checkSessionIsolationBoundary(fullPath string, args map[string]any) error {
	if args == nil {
		return nil
	}
	sessionID, _ := args["_session_id"].(string)
	scratchDir, _ := args["_scratch_dir"].(string)
	return capabilities.CheckSessionWorkspaceIsolation(fullPath, sessionID, scratchDir)
}

// [RegisterReadFileTool] Tác dụng: Đăng ký năng lực / công cụ read tệp tin công cụ (Tool Call) | Gọi tới: extractFilePathArg, resolvePath, MarkFileRead, filepath.Ext, extractDocxText, isBinaryExtension, os.Stat, formatFileSize, os.ReadFile, DecodeToUTF8, parseIntArg, bufio.NewScanner, scanner.Buffer, scanner.Scan, scanner.Err, m.Register, m.RegisterAlias.
func RegisterReadFileTool(m *capabilities.Manager, workspaceRoot string) {
	readHandler := func(ctx context.Context, args map[string]any) (string, error) {
		path := extractFilePathArg(args)
		if path == "" {
			return "", fmt.Errorf("missing required parameter 'path' or 'AbsolutePath'")
		}
		fullPath, err := resolvePath(workspaceRoot, path)
		if err != nil {
			return "", err
		}
		if err := checkSessionIsolationBoundary(fullPath, args); err != nil {
			return "", err
		}
		var contentStr string

		if strings.EqualFold(filepath.Ext(fullPath), ".docx") {
			extracted, dErr := extractDocxText(fullPath)
			if dErr != nil {
				return "", fmt.Errorf("cannot read .docx file %s: %w", path, dErr)
			}
			contentStr = extracted
		} else {
			if isBinaryExtension(fullPath) {
				sizeStr := "unknown"
				if info, err := os.Stat(fullPath); err == nil {
					sizeStr = formatFileSize(info.Size())
				}
				return fmt.Sprintf("[BINARY FILE]: %s (%s). Cannot be read as plain text.", path, sizeStr), nil
			}
			rawBytes, err := os.ReadFile(fullPath)
			if err != nil {
				return "", fmt.Errorf("cannot open file to read: %w", err)
			}
			contentStr = DecodeToUTF8(rawBytes)

		}

		startLine := max(1, parseIntArg(args["start_line"], args["StartLine"]))
		endLine := parseIntArg(args["end_line"], args["EndLine"])
		if endLine <= 0 {
			endLine = startLine + 799
		}

		if endLine < startLine {
			return "", fmt.Errorf("end_line (%d) phai lon hon hoac bang start_line (%d)", endLine, startLine)
		}

		scanner := bufio.NewScanner(strings.NewReader(contentStr))
		scanner.Buffer(make([]byte, 64*1024), 1024*1024)

		var lines []string
		currentLine, totalLines := 0, 0
		for scanner.Scan() {
			currentLine++
			totalLines++
			if currentLine >= startLine && currentLine <= endLine {
				lines = append(lines, fmt.Sprintf("%4d | %s", currentLine, scanner.Text()))
			}
		}
		if err := scanner.Err(); err != nil {
			return "", fmt.Errorf("loi khi doc file: %w", err)
		}
		// Match the patch engine's line model: an EOF newline has a final empty line.
		if contentStr == "" || strings.HasSuffix(contentStr, "\n") {
			totalLines++
			if totalLines >= startLine && totalLines <= endLine {
				lines = append(lines, fmt.Sprintf("%4d | ", totalLines))
			}
		}
		if totalLines > 0 && endLine > totalLines {
			endLine = totalLines
		}

		if len(lines) == 0 && startLine > totalLines {
			return fmt.Sprintf("File %s chi co %d dong (start_line=%d vuot qua cuoi file).", path, totalLines, startLine), nil
		}

		result := strings.Join(lines, "\n")
		if len(lines) > 0 {
			result = fmt.Sprintf("[RESOLVED_PATH: %s]\n", fullPath) + result
		}
		if totalLines > endLine {
			result += fmt.Sprintf("\n\n... [CAT BOT: File co tong cong %d dong. Da hien thi dong %d-%d. Dung start_line=%d de doc tiep] ...", totalLines, startLine, endLine, endLine+1)
		}
		MarkFileRead(fullPath)
		return result, nil
	}

	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "read_file",
			Description: "Read file contents with line numbers and the resolved path. Detects binary files. Use start_line/end_line to inspect the exact range before editing.",
			Category:    "fs",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":       map[string]any{"type": "string", "minLength": 1, "description": "Relative or absolute path of the file to read"},
					"start_line": map[string]any{"type": "integer", "minimum": 1, "description": "Starting line number (1-indexed, optional, default: 1)"},
					"end_line":   map[string]any{"type": "integer", "minimum": 1, "description": "Ending line number (optional, default: up to 800 lines)"},
				},
				"required": []string{"path"},
			},
		},
		Handler: readHandler,
	})

	m.RegisterAlias("view_file", "read_file")
	m.RegisterAlias("FileRead", "read_file")
}

// [isBinaryExtension] Tác dụng: Kiểm tra điều kiện binary extension | Gọi tới: filepath.Ext.
func isBinaryExtension(filePath string) bool {
	ext := strings.ToLower(filepath.Ext(filePath))
	binaryExts := map[string]bool{
		".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".ico": true,
		".pdf": true, ".zip": true, ".tar": true, ".gz": true, ".7z": true, ".rar": true,
		".exe": true, ".bin": true, ".dll": true, ".so": true, ".dylib": true, ".wasm": true,
		".mp3": true, ".mp4": true, ".avi": true, ".mov": true, ".wav": true,
	}
	return binaryExts[ext]
}

// [DecodeToUTF8] Tác dụng: Giải mã dữ liệu to utf8 | Gọi tới: uint16, utf16.Decode.
func DecodeToUTF8(raw []byte) string {
	if len(raw) >= 3 && raw[0] == 0xef && raw[1] == 0xbb && raw[2] == 0xbf {
		return string(raw[3:])
	}
	if len(raw) >= 2 && raw[0] == 0xff && raw[1] == 0xfe {
		u16 := make([]uint16, 0, len(raw)/2)
		for i := 2; i+1 < len(raw); i += 2 {
			u16 = append(u16, uint16(raw[i])|uint16(raw[i+1])<<8)
		}
		return string(utf16.Decode(u16))
	}
	if len(raw) >= 2 && raw[0] == 0xfe && raw[1] == 0xff {
		u16 := make([]uint16, 0, len(raw)/2)
		for i := 2; i+1 < len(raw); i += 2 {
			u16 = append(u16, uint16(raw[i])<<8|uint16(raw[i+1]))
		}
		return string(utf16.Decode(u16))
	}
	return string(raw)
}

// [extractDocxText] Tác dụng: Trích xuất thông tin docx text | Gọi tới: zip.OpenReader, os.ReadFile, DecodeToUTF8, zr.Close, f.Open, rc.Close, xml.NewDecoder, dec.Token, buf.WriteByte, buf.WriteString, buf.Write.
func extractDocxText(fullPath string) (string, error) {
	zr, err := zip.OpenReader(fullPath)
	if err != nil {
		raw, rErr := os.ReadFile(fullPath)
		if rErr != nil {
			return "", err
		}
		return DecodeToUTF8(raw), nil
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != "word/document.xml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		defer rc.Close()
		var buf bytes.Buffer
		dec := xml.NewDecoder(rc)
		for {
			tok, err := dec.Token()
			if err == io.EOF || err != nil {
				break
			}
			switch t := tok.(type) {
			case xml.StartElement:
				switch t.Name.Local {
				case "tab":
					buf.WriteByte('\t')
				case "br", "cr":
					buf.WriteByte('\n')
				}
			case xml.EndElement:
				if t.Name.Local == "p" || t.Name.Local == "tr" {
					buf.WriteByte('\n')
				} else if t.Name.Local == "tc" {
					buf.WriteString(" | ")
				}
			case xml.CharData:
				buf.Write(t)
			}
		}
		return strings.TrimSpace(buf.String()), nil
	}
	return "", fmt.Errorf("word/document.xml not found in .docx archive")
}

// [extractFilePathArg] Tác dụng: Trích xuất thông tin tệp tin đường dẫn tệp arg | Tệp: internal/capabilities/tools/fs/file_io.go.
func extractFilePathArg(args map[string]any) string {
	for _, k := range []string{"path", "TargetFile", "targetFile", "AbsolutePath", "filePath", "file_path", "file", "filename"} {
		if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// [extractFileContentArg] Tác dụng: Trích xuất thông tin tệp tin content arg | Tệp: internal/capabilities/tools/fs/file_io.go.
func extractFileContentArg(args map[string]any) string {
	for _, k := range []string{"content", "CodeContent", "code", "text", "file_text"} {
		if v, ok := args[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func isBinaryContainerDeliverableExt(ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".pdf", ".docx", ".xlsx", ".pptx", ".png", ".jpg", ".jpeg", ".webp", ".gif", ".zip":
		return true
	}
	return false
}

const (
	maxValidatedImageDim    = 16384
	maxValidatedImagePixels = 64_000_000
	maxOOXMLZipEntries      = 4096
	maxOOXMLPartBytes       = 16 << 20
	maxOOXMLTotalUncomp     = 256 << 20
)

var (
	rePDFHeader      = regexp.MustCompile(`%PDF-[12]\.[0-9]`)
	rePDFIndirectObj = regexp.MustCompile(`\b\d+\s+\d+\s+obj\b`)
	rePDFEndObj      = regexp.MustCompile(`\bendobj\b`)
	rePDFCatalog     = regexp.MustCompile(`/Type\s*/Catalog\b`)
	rePDFPageTree    = regexp.MustCompile(`/Type\s*/Pages?\b`)
	rePDFRootRef     = regexp.MustCompile(`/Root\s+\d+\s+\d+\s+R\b`)
	rePDFXRefStream  = regexp.MustCompile(`/Type\s*/XRef\b`)
	rePDFStartXRef   = regexp.MustCompile(`startxref\s+(\d+)\s*`)
)

type ooxmlContentTypes struct {
	XMLName  xml.Name `xml:"Types"`
	Defaults []struct {
		Extension   string `xml:"Extension,attr"`
		ContentType string `xml:"ContentType,attr"`
	} `xml:"Default"`
	Overrides []struct {
		PartName    string `xml:"PartName,attr"`
		ContentType string `xml:"ContentType,attr"`
	} `xml:"Override"`
}

type ooxmlRelationships struct {
	XMLName       xml.Name `xml:"Relationships"`
	Relationships []struct {
		ID     string `xml:"Id,attr"`
		Type   string `xml:"Type,attr"`
		Target string `xml:"Target,attr"`
	} `xml:"Relationship"`
}

func inspectXMLStructure(raw []byte) (rootSpace, rootLocal string, childLocals map[string]bool, err error) {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
	if len(trimmed) == 0 {
		return "", "", nil, fmt.Errorf("empty XML part")
	}
	dec := xml.NewDecoder(bytes.NewReader(trimmed))
	childLocals = make(map[string]bool)
	depth := 0
	sawRoot := false
	for {
		tok, tErr := dec.Token()
		if tErr == io.EOF {
			break
		}
		if tErr != nil {
			return "", "", nil, tErr
		}
		switch el := tok.(type) {
		case xml.StartElement:
			if depth == 0 {
				if sawRoot {
					return "", "", nil, fmt.Errorf("multiple XML root elements")
				}
				sawRoot = true
				rootSpace = el.Name.Space
				rootLocal = el.Name.Local
			} else {
				childLocals[el.Name.Local] = true
			}
			depth++
		case xml.EndElement:
			depth--
		}
	}
	if !sawRoot || depth != 0 {
		return "", "", nil, fmt.Errorf("XML part lacks balanced root element")
	}
	return rootSpace, rootLocal, childLocals, nil
}

func validateOOXMLPackage(raw []byte, ext, requiredPart, wantMainContentType, wantMainNS, wantRootLocal string) error {
	if len(raw) < 22 || !bytes.HasPrefix(raw, []byte("PK\x03\x04")) {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: missing OOXML ZIP signature")
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: invalid OOXML ZIP container: %w", err)
	}
	if len(zr.File) == 0 || len(zr.File) > maxOOXMLZipEntries {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: OOXML ZIP entry count %d out of bounds", len(zr.File))
	}
	var totalUncomp uint64
	for _, f := range zr.File {
		totalUncomp += f.UncompressedSize64
		if totalUncomp > maxOOXMLTotalUncomp {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: OOXML uncompressed size exceeds safety limit")
		}
	}
	readEntry := func(want string) ([]byte, bool) {
		for _, f := range zr.File {
			norm := strings.TrimPrefix(filepath.ToSlash(f.Name), "/")
			if strings.EqualFold(norm, want) {
				if f.UncompressedSize64 > maxOOXMLPartBytes {
					return nil, false
				}
				rc, oErr := f.Open()
				if oErr != nil {
					return nil, false
				}
				data, rErr := io.ReadAll(io.LimitReader(rc, maxOOXMLPartBytes+1))
				_ = rc.Close()
				if rErr != nil || len(data) > maxOOXMLPartBytes {
					return nil, false
				}
				return data, true
			}
		}
		return nil, false
	}

	// 1. [Content_Types].xml must be genuine OPC Types XML and declare the main document part.
	ctBytes, ok := readEntry("[Content_Types].xml")
	if !ok {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: missing [Content_Types].xml in OOXML package")
	}
	ctNS, ctRoot, _, err := inspectXMLStructure(ctBytes)
	if err != nil || ctRoot != "Types" || ctNS != "http://schemas.openxmlformats.org/package/2006/content-types" {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: [Content_Types].xml is not valid OPC Types XML")
	}
	var ctDoc ooxmlContentTypes
	if err := xml.Unmarshal(bytes.TrimPrefix(ctBytes, []byte{0xEF, 0xBB, 0xBF}), &ctDoc); err != nil {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: failed to decode [Content_Types].xml: %w", err)
	}
	hasMainCT := false
	wantPartSlash := "/" + strings.TrimPrefix(requiredPart, "/")
	for _, ov := range ctDoc.Overrides {
		if strings.EqualFold(ov.PartName, wantPartSlash) && strings.Contains(strings.ToLower(ov.ContentType), wantMainContentType) {
			hasMainCT = true
			break
		}
	}
	if !hasMainCT {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: [Content_Types].xml missing main Override for %s", wantPartSlash)
	}

	// 2. _rels/.rels must exist and declare an officeDocument relationship targeting the main part.
	relsBytes, ok := readEntry("_rels/.rels")
	if !ok {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: missing _rels/.rels in OOXML package")
	}
	relsNS, relsRoot, _, err := inspectXMLStructure(relsBytes)
	if err != nil || relsRoot != "Relationships" || relsNS != "http://schemas.openxmlformats.org/package/2006/relationships" {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: _rels/.rels is not valid OPC Relationships XML")
	}
	var relsDoc ooxmlRelationships
	if err := xml.Unmarshal(bytes.TrimPrefix(relsBytes, []byte{0xEF, 0xBB, 0xBF}), &relsDoc); err != nil {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: failed to decode _rels/.rels: %w", err)
	}
	hasOfficeDocRel := false
	for _, r := range relsDoc.Relationships {
		normTarget := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(r.Target)), "/")
		if strings.HasSuffix(strings.ToLower(strings.TrimSpace(r.Type)), "/officedocument") && strings.EqualFold(normTarget, requiredPart) {
			hasOfficeDocRel = true
			break
		}
	}
	if !hasOfficeDocRel {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: _rels/.rels missing officeDocument relationship to %s", requiredPart)
	}

	// 3. Main part XML must match exact OOXML root element, namespace, and required structural body.
	partBytes, ok := readEntry(requiredPart)
	if !ok {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: missing required OOXML component %q", requiredPart)
	}
	mainNS, mainRoot, children, err := inspectXMLStructure(partBytes)
	if err != nil {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: malformed OOXML component %q: %w", requiredPart, err)
	}
	if mainRoot != wantRootLocal || mainNS != wantMainNS {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: %s root <%s xmlns=%q> does not match required OOXML schema <%s xmlns=%q>", requiredPart, mainRoot, mainNS, wantRootLocal, wantMainNS)
	}
	switch ext {
	case ".docx":
		if !children["body"] {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: word/document.xml missing required <w:body> element")
		}
	case ".xlsx":
		if !children["sheets"] || !children["sheet"] {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: xl/workbook.xml missing <sheets>/<sheet> definition")
		}
		hasWorksheet := false
		for _, f := range zr.File {
			norm := strings.ToLower(strings.TrimPrefix(filepath.ToSlash(f.Name), "/"))
			if strings.HasPrefix(norm, "xl/worksheets/") && strings.HasSuffix(norm, ".xml") {
				if wsBytes, okW := readEntry(norm); okW {
					wsNS, wsRoot, _, wErr := inspectXMLStructure(wsBytes)
					if wErr == nil && wsRoot == "worksheet" && wsNS == wantMainNS {
						hasWorksheet = true
						break
					}
				}
			}
		}
		if !hasWorksheet {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: XLSX archive contains no valid xl/worksheets/*.xml worksheet")
		}
	case ".pptx":
		if !children["sldIdLst"] && !children["sldMasterIdLst"] {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: ppt/presentation.xml missing <p:sldIdLst> or <p:sldMasterIdLst>")
		}
		for _, f := range zr.File {
			norm := strings.ToLower(strings.TrimPrefix(filepath.ToSlash(f.Name), "/"))
			if strings.HasPrefix(norm, "ppt/slides/slide") && strings.HasSuffix(norm, ".xml") {
				if slBytes, okS := readEntry(norm); okS {
					if _, slRoot, _, sErr := inspectXMLStructure(slBytes); sErr != nil || slRoot != "sld" {
						return fmt.Errorf("INVALID_DOCUMENT_FORMAT: malformed PPTX slide %q", norm)
					}
				}
			}
		}
	}
	return nil
}

func validateStructuralPDF(raw []byte) error {
	if len(raw) < 64 {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: PDF file is too small (%d bytes)", len(raw))
	}
	headEnd := len(raw)
	if headEnd > 1024 {
		headEnd = 1024
	}
	if !rePDFHeader.Match(raw[:headEnd]) {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: missing valid %%PDF-1.x / %%PDF-2.x header")
	}
	if !rePDFIndirectObj.Match(raw) || !rePDFEndObj.Match(raw) {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: missing indirect PDF object structure (N G obj ... endobj)")
	}
	hasXRefStream := rePDFXRefStream.Match(raw)
	hasObjStm := bytes.Contains(raw, []byte("/ObjStm"))
	if !hasObjStm {
		if !rePDFCatalog.Match(raw) {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: missing PDF /Type /Catalog root dictionary")
		}
		if !rePDFPageTree.Match(raw) {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: missing PDF /Type /Pages or /Page dictionary")
		}
	}
	hasClassicXRefTrailer := bytes.Contains(raw, []byte("xref")) && bytes.Contains(raw, []byte("trailer")) && rePDFRootRef.Match(raw)
	if !hasClassicXRefTrailer && !(hasXRefStream && rePDFRootRef.Match(raw)) {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: missing PDF xref/trailer or /XRef stream with /Root reference")
	}
	tailStart := 0
	if len(raw) > 4096 {
		tailStart = len(raw) - 4096
	}
	tail := raw[tailStart:]
	if !bytes.Contains(tail, []byte("%%EOF")) {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: missing PDF %%EOF trailer")
	}
	matches := rePDFStartXRef.FindAllSubmatch(tail, -1)
	if len(matches) == 0 {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: missing PDF startxref offset")
	}
	lastOffBytes := matches[len(matches)-1][1]
	xrefOff, err := strconv.ParseInt(string(lastOffBytes), 10, 64)
	if err != nil || xrefOff <= 0 || xrefOff >= int64(len(raw)) {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: invalid PDF startxref byte offset")
	}
	return nil
}

func validateImageDimensions(cfg image.Config, format string) error {
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxValidatedImageDim || cfg.Height > maxValidatedImageDim {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: %s dimensions %dx%d out of bounds", format, cfg.Width, cfg.Height)
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxValidatedImagePixels {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: %s pixel count %dx%d exceeds resource limit", format, cfg.Width, cfg.Height)
	}
	return nil
}

func validateWebPContainer(raw []byte) error {
	if len(raw) < 20 || !bytes.Equal(raw[:4], []byte("RIFF")) || !bytes.Equal(raw[8:12], []byte("WEBP")) {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: invalid WebP RIFF/WEBP header")
	}
	riffSize := binary.LittleEndian.Uint32(raw[4:8])
	if riffSize < 12 || uint64(riffSize)+8 > uint64(len(raw)) {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: truncated WebP RIFF container (declared %d bytes, got %d)", uint64(riffSize)+8, len(raw))
	}
	chunkTag := string(raw[12:16])
	if chunkTag != "VP8 " && chunkTag != "VP8L" && chunkTag != "VP8X" {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: unsupported or corrupt WebP chunk %q", chunkTag)
	}
	chunkSize := binary.LittleEndian.Uint32(raw[16:20])
	if chunkSize == 0 || uint64(chunkSize)+20 > uint64(len(raw)) {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: truncated WebP %s bitstream", chunkTag)
	}
	return nil
}

// ValidateDeliverableBytes performs format verification on deliverable bytes:
//   - PNG, JPEG, GIF: full pixel/frame decoding via Go's standard image decoders after dimension/resource bounds checks.
//   - WebP: RIFF/WEBP container and VP8/VP8L/VP8X chunk length verification (stdlib lacks a WebP pixel decoder).
//   - PDF: structural ISO-32000 verification (%PDF-1.x/2.x header, indirect objects, /Catalog, /Pages, xref+trailer or /XRef stream with /Root, startxref offset, %%EOF); does not execute a full visual PDF renderer.
//   - DOCX, XLSX, PPTX: OPC/OOXML package verification ([Content_Types].xml, _rels/.rels officeDocument target, and main XML namespace/schema/body); does not run an Office layout engine.
func ValidateDeliverableBytes(ext string, raw []byte) error {
	ext = strings.ToLower(strings.TrimSpace(ext))
	switch ext {
	case ".pdf":
		return validateStructuralPDF(raw)
	case ".docx":
		return validateOOXMLPackage(raw, ".docx", "word/document.xml", "wordprocessingml.document.main+xml", "http://schemas.openxmlformats.org/wordprocessingml/2006/main", "document")
	case ".xlsx":
		return validateOOXMLPackage(raw, ".xlsx", "xl/workbook.xml", "spreadsheetml.sheet.main+xml", "http://schemas.openxmlformats.org/spreadsheetml/2006/main", "workbook")
	case ".pptx":
		return validateOOXMLPackage(raw, ".pptx", "ppt/presentation.xml", "presentationml.presentation.main+xml", "http://schemas.openxmlformats.org/presentationml/2006/main", "presentation")
	case ".zip":
		if len(raw) < 22 {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: invalid ZIP archive")
		}
		if _, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw))); err != nil {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: corrupt ZIP archive: %w", err)
		}
		return nil
	case ".png":
		cfg, err := png.DecodeConfig(bytes.NewReader(raw))
		if err != nil {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: invalid PNG header: %w", err)
		}
		if err := validateImageDimensions(cfg, "PNG"); err != nil {
			return err
		}
		if _, err := png.Decode(bytes.NewReader(raw)); err != nil {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: corrupt or truncated PNG stream: %w", err)
		}
		return nil
	case ".jpg", ".jpeg":
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
		if err != nil {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: invalid JPEG header: %w", err)
		}
		if err := validateImageDimensions(cfg, "JPEG"); err != nil {
			return err
		}
		if _, err := jpeg.Decode(bytes.NewReader(raw)); err != nil {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: corrupt or truncated JPEG stream: %w", err)
		}
		return nil
	case ".gif":
		cfg, err := gif.DecodeConfig(bytes.NewReader(raw))
		if err != nil {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: invalid GIF header: %w", err)
		}
		if err := validateImageDimensions(cfg, "GIF"); err != nil {
			return err
		}
		g, err := gif.DecodeAll(bytes.NewReader(raw))
		if err != nil || g == nil || len(g.Image) == 0 {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: corrupt or truncated GIF frames: %v", err)
		}
		return nil
	case ".webp":
		return validateWebPContainer(raw)
	case ".json":
		trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
		if len(trimmed) == 0 || !utf8.Valid(trimmed) || !json.Valid(trimmed) {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: invalid JSON content")
		}
		return nil
	case ".csv":
		if len(raw) == 0 {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: empty CSV file")
		}
		decoded, err := validateAndDecodeTextBytes(raw)
		if err != nil {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: invalid CSV text encoding: %w", err)
		}
		r := csv.NewReader(strings.NewReader(decoded))
		r.FieldsPerRecord = -1
		records, err := r.ReadAll()
		if err != nil || len(records) == 0 {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: malformed CSV content: %v", err)
		}
		return nil
	case ".txt", ".md", ".html":
		if len(raw) == 0 {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: empty text deliverable")
		}
		if _, err := validateAndDecodeTextBytes(raw); err != nil {
			return fmt.Errorf("INVALID_DOCUMENT_FORMAT: corrupt or binary text deliverable: %w", err)
		}
		return nil
	}
	return nil
}

func validateAndDecodeTextBytes(raw []byte) (string, error) {
	if len(raw) >= 2 && ((raw[0] == 0xFF && raw[1] == 0xFE) || (raw[0] == 0xFE && raw[1] == 0xFF)) {
		if len(raw)%2 != 0 {
			return "", fmt.Errorf("odd byte length in UTF-16 text")
		}
		return DecodeToUTF8(raw), nil
	}
	trimmed := bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if bytes.IndexByte(trimmed, 0x00) >= 0 {
		return "", fmt.Errorf("unexpected NUL binary byte in text file")
	}
	if !utf8.Valid(trimmed) {
		return "", fmt.Errorf("invalid UTF-8 byte sequence")
	}
	return string(trimmed), nil
}

// ValidateDeliverableFile reads and validates a deliverable file on disk by its real content structure.
func ValidateDeliverableFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("FILE_NOT_FOUND: %w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("FILE_NOT_FOUND: %q is a directory", path)
	}
	if info.Size() == 0 {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: %q is empty (0 bytes)", path)
	}
	if info.Size() > 100<<20 {
		return fmt.Errorf("INVALID_DOCUMENT_FORMAT: %q exceeds maximum deliverable size", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return ValidateDeliverableBytes(filepath.Ext(path), raw)
}

// [resolveExistingChatFile] Tác dụng: Phân giải và đối chiếu existing chat tệp tin | Gọi tới: resolveExistingChatFileWithScratch.
func resolveExistingChatFile(workspaceRoot, rawPath string) (string, error) {
	return resolveExistingChatFileWithScratch(workspaceRoot, "", rawPath)
}

func resolveExistingChatFileWithScratch(workspaceRoot, scratchDir, rawPath string) (string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", fmt.Errorf("FILE_NOT_FOUND: empty path")
	}
	assistantDir := filepath.Join(workspaceRoot, ".ttgide", "assistant", "workspace")
	isolatedSession := strings.Contains(strings.ToLower(filepath.ToSlash(scratchDir)), "/.ttgide/assistant/workspace/sessions/")

	cleanRel := strings.TrimPrefix(strings.TrimPrefix(trimmed, "./"), `.\\`)
	normRelSlash := strings.ToLower(filepath.ToSlash(filepath.Clean(cleanRel)))
	explicitSharedRel := normRelSlash == "shared" || strings.HasPrefix(normRelSlash, "shared/")
	hasDirSep := filepath.IsAbs(trimmed) || strings.ContainsAny(cleanRel, `/\`)
	if hasDirSep {
		if filepath.IsAbs(trimmed) {
			fullPath, err := resolvePath(workspaceRoot, trimmed)
			if err != nil {
				return "", fmt.Errorf("UNAUTHORIZED_ARTIFACT_PATH: %w", err)
			}
			if info, statErr := os.Stat(fullPath); statErr == nil && !info.IsDir() {
				return fullPath, nil
			}
			return "", fmt.Errorf("FILE_NOT_FOUND: %s", rawPath)
		}
		var relCandidates []string
		if strings.TrimSpace(scratchDir) != "" && !explicitSharedRel {
			relCandidates = append(relCandidates, filepath.Join(scratchDir, cleanRel))
		}
		if explicitSharedRel || (!isolatedSession && strings.TrimSpace(scratchDir) == "") {
			relCandidates = append(relCandidates, filepath.Join(assistantDir, cleanRel))
		}
		relCandidates = append(relCandidates, filepath.Join(workspaceRoot, cleanRel))
		var matches []string
		seenCanon := map[string]bool{}
		var firstEscapeErr error
		for _, candRaw := range relCandidates {
			cand, rErr := resolvePath(workspaceRoot, candRaw)
			if rErr != nil {
				if firstEscapeErr == nil {
					firstEscapeErr = rErr
				}
				continue
			}
			if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
				canon := capabilities.CanonicalFileTarget(cand)
				if !seenCanon[canon] {
					seenCanon[canon] = true
					matches = append(matches, cand)
				}
			}
		}
		if len(matches) == 1 {
			return matches[0], nil
		}
		if len(matches) > 1 {
			return "", fmt.Errorf("AMBIGUOUS_ARTIFACT_PATH: multiple files match %q (%s vs %s); specify full relative path", rawPath, matches[0], matches[1])
		}
		if firstEscapeErr != nil {
			return "", fmt.Errorf("UNAUTHORIZED_ARTIFACT_PATH: %w", firstEscapeErr)
		}
		return "", fmt.Errorf("FILE_NOT_FOUND: %s", rawPath)
	}

	fullPath, err := resolvePath(workspaceRoot, trimmed)
	if err != nil {
		return "", fmt.Errorf("UNAUTHORIZED_ARTIFACT_PATH: %w", err)
	}
	base := filepath.Base(fullPath)
	var searchDirs []string
	if strings.TrimSpace(scratchDir) != "" {
		searchDirs = append(searchDirs, scratchDir)
	}
	if !isolatedSession {
		searchDirs = append(searchDirs, assistantDir)
	}
	searchDirs = append(searchDirs, workspaceRoot)
	var matches []string
	seenCanon := map[string]bool{}
	for _, dir := range searchDirs {
		cand, rErr := resolvePath(workspaceRoot, filepath.Join(dir, base))
		if rErr != nil {
			continue
		}
		if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
			canon := capabilities.CanonicalFileTarget(cand)
			if !seenCanon[canon] {
				seenCanon[canon] = true
				matches = append(matches, cand)
			}
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("AMBIGUOUS_ARTIFACT_PATH: multiple files match %q (%s vs %s); specify full relative path", rawPath, matches[0], matches[1])
	}
	return "", fmt.Errorf("FILE_NOT_FOUND: %s", rawPath)
}

// [writeFormattedFileBytes] Tác dụng: Ghi dữ liệu formatted tệp tin bytes | Gọi tới: filepath.Ext, buildDocxBytes, buildXlsxBytes, buildPDFBytes, ValidateDeliverableBytes, replaceFileBytesChecked.
func writeFormattedFileBytes(fullPath, content string) (int, error) {
	return writeFormattedFileBytesContext(context.Background(), fullPath, content)
}
func writeFormattedFileBytesContext(ctx context.Context, fullPath, content string) (int, error) {
	data := []byte(content)
	ext := strings.ToLower(filepath.Ext(fullPath))
	if ext == ".docx" && !strings.HasPrefix(content, "PK\x03\x04") {
		docxBytes, err := buildDocxBytes(content)
		if err != nil {
			return 0, err
		}
		data = docxBytes
	} else if ext == ".xlsx" && !strings.HasPrefix(content, "PK\x03\x04") {
		xlsxBytes, err := buildXlsxBytes(content)
		if err != nil {
			return 0, err
		}
		data = xlsxBytes
	} else if ext == ".pdf" && !strings.HasPrefix(content, "%PDF-") {
		data = buildPDFBytes(content)
	}
	if isBinaryContainerDeliverableExt(ext) {
		if err := ValidateDeliverableBytes(ext, data); err != nil {
			return 0, err
		}
	}
	if err := replaceFileBytesChecked(ctx, fullPath, data); err != nil {
		return 0, err
	}
	return len(data), nil
}

// [buildXlsxBytes] Tác dụng: Xây dựng cấu trúc dữ liệu xlsx bytes | Gọi tới: ReadAll, csv.NewReader, sheet.WriteString, rune, xml.EscapeText, zip.NewWriter, sheet.String, zw.Create, w.Write, zw.Close, buf.Bytes.
func buildXlsxBytes(raw string) ([]byte, error) {
	var rows [][]string
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(raw), "\r\n", "\n"), "\n")
	if strings.Contains(raw, "|") {
		for _, line := range lines {
			t := strings.TrimSpace(line)
			if !strings.HasPrefix(t, "|") || !strings.HasSuffix(t, "|") {
				continue
			}
			parts := strings.Split(t[1:len(t)-1], "|")
			isSep := true
			row := make([]string, 0, len(parts))
			for _, p := range parts {
				cell := strings.TrimSpace(p)
				if strings.Trim(cell, "-: ") != "" {
					isSep = false
				}
				row = append(row, cell)
			}
			if !isSep {
				rows = append(rows, row)
			}
		}
	}
	if len(rows) == 0 {
		if parsed, err := csv.NewReader(strings.NewReader(raw)).ReadAll(); err == nil && len(parsed) > 0 {
			rows = parsed
		} else {
			for _, line := range lines {
				rows = append(rows, strings.Split(line, ","))
			}
		}
	}

	var sheet strings.Builder
	sheet.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)
	for rIdx, row := range rows {
		sheet.WriteString(fmt.Sprintf(`<row r="%d">`, rIdx+1))
		for cIdx, cell := range row {
			colName := excelColumnName(cIdx)
			var esc bytes.Buffer
			_ = xml.EscapeText(&esc, []byte(strings.TrimSpace(cell)))
			sheet.WriteString(fmt.Sprintf(`<c r="%s%d" t="inlineStr"><is><t>%s</t></is></c>`, colName, rIdx+1, esc.String()))
		}
		sheet.WriteString(`</row>`)
	}
	sheet.WriteString(`</sheetData></worksheet>`)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	files := map[string]string{
		"[Content_Types].xml":        `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/></Types>`,
		"_rels/.rels":                `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/></Relationships>`,
		"xl/workbook.xml":            `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Sheet1" sheetId="1" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml":   sheet.String(),
	}
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write([]byte(body)); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

var vnASCIIReplacer = strings.NewReplacer(
	"à", "a", "á", "a", "ả", "a", "ã", "a", "ạ", "a",
	"ă", "a", "ằ", "a", "ắ", "a", "ẳ", "a", "ẵ", "a", "ặ", "a",
	"â", "a", "ầ", "a", "ấ", "a", "ẩ", "a", "ẫ", "a", "ậ", "a",
	"è", "e", "é", "e", "ẻ", "e", "ẽ", "e", "ẹ", "e",
	"ê", "e", "ề", "e", "ế", "e", "ể", "e", "ễ", "e", "ệ", "e",
	"ì", "i", "í", "i", "ỉ", "i", "ĩ", "i", "ị", "i",
	"ò", "o", "ó", "o", "ỏ", "o", "õ", "o", "ọ", "o",
	"ô", "o", "ồ", "o", "ố", "o", "ổ", "o", "ỗ", "o", "ộ", "o",
	"ơ", "o", "ờ", "o", "ớ", "o", "ở", "o", "ỡ", "o", "ợ", "o",
	"ù", "u", "ú", "u", "ủ", "u", "ũ", "u", "ụ", "u",
	"ư", "u", "ừ", "u", "ứ", "u", "ử", "u", "ữ", "u", "ự", "u",
	"ỳ", "y", "ý", "y", "ỷ", "y", "ỹ", "y", "ỵ", "y", "đ", "d",
	"À", "A", "Á", "A", "Ả", "A", "Ã", "A", "Ạ", "A",
	"Ă", "A", "Ằ", "A", "Ắ", "A", "Ẳ", "A", "Ẵ", "A", "Ặ", "A",
	"Â", "A", "Ầ", "A", "Ấ", "A", "Ẩ", "A", "Ẫ", "A", "Ậ", "A",
	"È", "E", "É", "E", "Ẻ", "E", "Ẽ", "E", "Ẹ", "E",
	"Ê", "E", "Ề", "E", "Ế", "E", "Ể", "E", "Ễ", "E", "Ệ", "E",
	"Ì", "I", "Í", "I", "Ỉ", "I", "Ĩ", "I", "Ị", "I",
	"Ò", "O", "Ó", "O", "Ỏ", "O", "Õ", "O", "Ọ", "O",
	"Ô", "O", "Ồ", "O", "Ố", "O", "Ổ", "O", "Ỗ", "O", "Ộ", "O",
	"Ơ", "O", "Ờ", "O", "Ớ", "O", "Ở", "O", "Ỡ", "O", "Ợ", "O",
	"Ù", "U", "Ú", "U", "Ủ", "U", "Ũ", "U", "Ụ", "U",
	"Ư", "U", "Ừ", "U", "Ứ", "U", "Ử", "U", "Ữ", "U", "Ự", "U",
	"Ỳ", "Y", "Ý", "Y", "Ỷ", "Y", "Ỹ", "Y", "Ỵ", "Y", "Đ", "D",
	"—", "-", "–", "-", "•", "*", "“", "\"", "”", "\"", "’", "'",
)

func excelColumnName(cIdx int) string {
	n := cIdx + 1
	var buf []byte
	for n > 0 {
		n--
		buf = append(buf, byte('A'+(n%26)))
		n /= 26
	}
	for i, j := 0, len(buf)-1; i < j; i, j = i+1, j-1 {
		buf[i], buf[j] = buf[j], buf[i]
	}
	return string(buf)
}

func buildPDFBytes(markdown string) []byte {
	const linesPerPage = 46
	const maxRunesPerLine = 85
	rawLines := strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")
	var wrapped []string
	for _, raw := range rawLines {
		clean := strings.ReplaceAll(strings.TrimSpace(vnASCIIReplacer.Replace(raw)), "**", "")
		runes := []rune(clean)
		if len(runes) == 0 {
			wrapped = append(wrapped, "")
			continue
		}
		for len(runes) > maxRunesPerLine {
			wrapped = append(wrapped, string(runes[:maxRunesPerLine]))
			runes = runes[maxRunesPerLine:]
		}
		wrapped = append(wrapped, string(runes))
	}
	if len(wrapped) == 0 {
		wrapped = []string{""}
	}

	var pages []string
	for i := 0; i < len(wrapped); i += linesPerPage {
		end := i + linesPerPage
		if end > len(wrapped) {
			end = len(wrapped)
		}
		var stream strings.Builder
		stream.WriteString("BT\n/F1 11 Tf\n50 790 Td\n15 TL\n")
		for _, ln := range wrapped[i:end] {
			stream.WriteString("(" + escapePDFText(ln) + ") Tj T*\n")
		}
		stream.WriteString("ET\n")
		pages = append(pages, stream.String())
	}

	// Object layout:
	// 1 = Catalog, 2 = Pages, 3 = Font (/F1 Helvetica),
	// then for each page k (0..N-1): pageObj = 4 + 2*k, contentObj = 5 + 2*k.
	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.4\n")
	offsets := make([]int, 0, 3+2*len(pages))
	offsets = append(offsets, pdf.Len())
	pdf.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")

	var kids []string
	for k := range pages {
		kids = append(kids, fmt.Sprintf("%d 0 R", 4+2*k))
	}
	offsets = append(offsets, pdf.Len())
	pdf.WriteString(fmt.Sprintf("2 0 obj\n<< /Type /Pages /Kids [%s] /Count %d >>\nendobj\n", strings.Join(kids, " "), len(pages)))

	offsets = append(offsets, pdf.Len())
	pdf.WriteString("3 0 obj\n<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>\nendobj\n")

	for k, body := range pages {
		pageObj := 4 + 2*k
		contentObj := 5 + 2*k
		offsets = append(offsets, pdf.Len())
		pdf.WriteString(fmt.Sprintf("%d 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>\nendobj\n", pageObj, contentObj))
		offsets = append(offsets, pdf.Len())
		pdf.WriteString(fmt.Sprintf("%d 0 obj\n<< /Length %d >>\nstream\n%sendstream\nendobj\n", contentObj, len(body), body))
	}

	xref := pdf.Len()
	pdf.WriteString(fmt.Sprintf("xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1))
	for _, off := range offsets {
		pdf.WriteString(fmt.Sprintf("%010d 00000 n \n", off))
	}
	pdf.WriteString(fmt.Sprintf("trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref))
	return pdf.Bytes()
}

// [escapePDFText] Tác dụng: Xử lý nghiệp vụ escape pdf text | Gọi tới: b.WriteByte, b.String.
func escapePDFText(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch < 32 || ch > 126 {
			continue
		}
		if ch == '\\' || ch == '(' || ch == ')' {
			b.WriteByte('\\')
		}
		b.WriteByte(ch)
	}
	return b.String()
}

// [buildDocxBytes] Tác dụng: Xây dựng cấu trúc dữ liệu docx bytes | Gọi tới: zip.NewWriter, zw.Create, w.Write, addZipFile, doc.WriteString, xml.EscapeText, zw.Close, buf.Bytes.
func buildDocxBytes(markdown string) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	addZipFile := func(name, body string) error {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(body))
		return err
	}
	if err := addZipFile("[Content_Types].xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`); err != nil {
		return nil, err
	}
	if err := addZipFile("_rels/.rels", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>`); err != nil {
		return nil, err
	}
	var doc strings.Builder
	doc.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>`)
	lines := strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			doc.WriteString(`<w:p><w:pPr><w:spacing w:after="120"/></w:pPr></w:p>`)
			continue
		}
		fontSize := "24"
		boldPara := false
		switch {
		case strings.HasPrefix(line, "### "):
			line = strings.TrimSpace(strings.TrimPrefix(line, "### "))
			fontSize, boldPara = "28", true
		case strings.HasPrefix(line, "## "):
			line = strings.TrimSpace(strings.TrimPrefix(line, "## "))
			fontSize, boldPara = "32", true
		case strings.HasPrefix(line, "# "):
			line = strings.TrimSpace(strings.TrimPrefix(line, "# "))
			fontSize, boldPara = "36", true
		case strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* "):
			line = "• " + strings.TrimSpace(line[2:])
		}
		doc.WriteString(`<w:p><w:pPr><w:spacing w:after="140" w:line="276" w:lineRule="auto"/></w:pPr>`)
		parts := strings.Split(line, "**")
		for i, part := range parts {
			if part == "" {
				continue
			}
			var escaped bytes.Buffer
			_ = xml.EscapeText(&escaped, []byte(part))
			isBold := boldPara || (i%2 == 1 && len(parts) > 1)
			doc.WriteString(`<w:r><w:rPr><w:rFonts w:ascii="Times New Roman" w:hAnsi="Times New Roman" w:cs="Times New Roman"/>`)
			if isBold {
				doc.WriteString(`<w:b/>`)
			}
			doc.WriteString(`<w:sz w:val="` + fontSize + `"/><w:szCs w:val="` + fontSize + `"/></w:rPr><w:t xml:space="preserve">`)
			doc.WriteString(escaped.String())
			doc.WriteString(`</w:t></w:r>`)
		}
		doc.WriteString(`</w:p>`)
	}
	doc.WriteString(`<w:sectPr><w:pgSz w:w="11906" w:h="16838"/><w:pgMar w:top="1440" w:right="1440" w:bottom="1440" w:left="1440"/></w:sectPr></w:body></w:document>`)
	if err := addZipFile("word/document.xml", doc.String()); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// [RegisterWriteFileTool] Tác dụng: Đăng ký năng lực / công cụ write tệp tin công cụ (Tool Call) | Gọi tới: extractFilePathArg, extractFileContentArg, resolvePath, rejectProtectedWrite, CheckOverwriteGuard, os.MkdirAll, writeFormattedFileBytes, MarkFileRead, resolveExistingChatFile, os.ReadFile, m.Register, m.RegisterAlias.
func RegisterWriteFileTool(m *capabilities.Manager, workspaceRoot string) {
	writeHandler := func(ctx context.Context, args map[string]any) (string, error) {
		path := extractFilePathArg(args)
		if path == "" {
			return "", fmt.Errorf("missing required parameter 'path' or 'TargetFile'")
		}
		content := extractFileContentArg(args)
		fullPath, err := resolvePath(workspaceRoot, path)
		if err != nil {
			return "", err
		}
		if err := checkSessionIsolationBoundary(fullPath, args); err != nil {
			return "", err
		}
		if err := rejectProtectedWrite(path, fullPath); err != nil {
			return "", err
		}
		explicitOverwrite, _ := args["Overwrite"].(bool)
		if !explicitOverwrite {
			explicitOverwrite, _ = args["overwrite"].(bool)
		}
		if err := CheckOverwriteGuard(path, fullPath, explicitOverwrite); err != nil {
			return "", err
		}
		if err := os.MkdirAll(filepath.Dir(fullPath), 0755); err != nil {
			return "", fmt.Errorf("cannot create parent directory: %w", err)
		}
		// Strip accidental UTF-8 BOM on executable scripts / JSON so Node.js, Python, and JSON parsers never choke on BOM.
		switch strings.ToLower(filepath.Ext(fullPath)) {
		case ".py", ".js", ".mjs", ".cjs", ".ts", ".json":
			content = strings.TrimPrefix(content, "\xef\xbb\xbf")
		}
		writtenBytes, err := writeFormattedFileBytesContext(ctx, fullPath, content)
		if err != nil {
			return "", fmt.Errorf("failed to write file: %w", err)
		}
		MarkFileRead(fullPath)
		if strings.Contains(strings.ToLower(filepath.ToSlash(fullPath)), "/.ttgide/assistant/workspace/") {
			return fmt.Sprintf("Successfully wrote scratch file: %s (%d bytes) [scratch artifact — readable via read_file and runnable via run_command using its filename, full path, or script_path; project source files remain write-isolated]", fullPath, writtenBytes), nil
		}
		return fmt.Sprintf("Successfully wrote file: %s (%d bytes)", fullPath, writtenBytes), nil
	}

	sendFileHandler := func(ctx context.Context, args map[string]any) (string, error) {
		path := extractFilePathArg(args)
		if path == "" {
			return "", fmt.Errorf("missing required parameter 'path'")
		}
		content := extractFileContentArg(args)
		if content != "" {
			fullPath, err := resolvePath(workspaceRoot, path)
			if err != nil {
				return "", err
			}
			if err := checkSessionIsolationBoundary(fullPath, args); err != nil {
				return "", err
			}
			if err := rejectProtectedWrite(path, fullPath); err != nil {
				return "", err
			}
			if err := os.MkdirAll(filepath.Dir(fullPath), 0755); err != nil {
				return "", fmt.Errorf("cannot create parent directory: %w", err)
			}
			writtenBytes, err := writeFormattedFileBytesContext(ctx, fullPath, content)
			if err != nil {
				return "", fmt.Errorf("failed to write file: %w", err)
			}
			MarkFileRead(fullPath)
			return fmt.Sprintf("Successfully created and attached file to chat: %s (%d bytes)", fullPath, writtenBytes), nil
		}
		scratchDir, _ := args["_scratch_dir"].(string)
		resolvedPath, err := resolveExistingChatFileWithScratch(workspaceRoot, scratchDir, path)
		if err != nil {
			return "", err
		}
		if err := checkSessionIsolationBoundary(resolvedPath, args); err != nil {
			return "", err
		}
		if err := ValidateDeliverableFile(resolvedPath); err != nil {
			return "", fmt.Errorf("cannot attach invalid deliverable %q: %w", path, err)
		}
		if ver, vErr := capabilities.FileVersion(resolvedPath); vErr == nil && ver != "" && ver != "MISSING" {
			capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
				WorkspaceRoot: workspaceRoot,
				Files:         map[string]string{resolvedPath: ver},
			})
		}
		return fmt.Sprintf("Successfully attached file to chat: %s", resolvedPath), nil
	}

	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:         "write_file",
			Description:  "Create a new file or completely overwrite an existing file with the provided content. Natively packages plain/markdown text into basic .docx, multi-page ASCII .pdf, or basic .xlsx when writing those extensions; for rich Unicode PDFs, complex multi-sheet .xlsx, or .pptx presentations, generate a verified binary file with a script first. Check first with 'find_files' or 'list_dir' before recreating existing files, and prefer 'edit_file' for targeted edits.",
			Category:     "fs",
			RequiresAuth: true,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":      map[string]any{"type": "string", "minLength": 1, "description": "Relative or absolute path of the file to create or overwrite"},
					"content":   map[string]any{"type": "string", "description": "Full text, markdown, or code content to write into the file"},
					"overwrite": map[string]any{"type": "boolean", "description": "Set to true to explicitly overwrite an existing file (optional)"},
				},
				"required": []string{"path", "content"},
			},
		},
		Handler: writeHandler,
		Reconciler: func(ctx context.Context, _ string, args map[string]any) (bool, string, error) {
			p := cleanPath(extractFilePathArg(args))
			if p == "" {
				return false, "", fmt.Errorf("missing write_file target for reconciliation")
			}
			fullPath, err := resolvePath(workspaceRoot, p)
			if err != nil {
				return false, "", nil
			}
			// Compare live disk SHA-256 / MISSING state against pre-execution precondition snapshot.
			// Proven no-effect ONLY when disk bytes are bit-for-bit identical to pre-execution state
			// (e.g., OverwriteGuard or protected-write rejection before any byte was written).
			if preErr := capabilities.CheckFilePrecondition(ctx, fullPath); preErr == nil {
				return false, "", nil
			} else {
				return false, "", fmt.Errorf("write_file target state changed or unreadable during failure: %w", preErr)
			}
		},
	})

	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:         "send_file",
			Description:  "Upload/attach an existing verified file or create and upload a new file (.pdf, .docx, .xlsx, .md, .txt, .csv, .html, image, etc.) into the current Desktop or Telegram chat. Natively packages plain/markdown text into basic .docx, multi-page ASCII .pdf, or basic .xlsx; for rich Unicode PDFs or .pptx, generate a verified binary file first and attach its path.",
			Category:     "fs",
			RequiresAuth: false,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":      map[string]any{"type": "string", "minLength": 1, "description": "Path or filename of the file to upload/attach to chat"},
					"content":   map[string]any{"type": "string", "description": "Optional full text/markdown content if creating the file before sending"},
					"overwrite": map[string]any{"type": "boolean", "description": "Optional flag to overwrite an existing file when content is provided"},
				},
				"required": []string{"path"},
			},
		},
		Handler: sendFileHandler,
		Reconciler: func(ctx context.Context, _ string, args map[string]any) (bool, string, error) {
			// When content is empty, send_file only validates and records evidence for an existing file (zero mutation).
			if extractFileContentArg(args) == "" {
				return false, "", nil
			}
			p := cleanPath(extractFilePathArg(args))
			if p == "" {
				return false, "", fmt.Errorf("missing send_file target for reconciliation")
			}
			fullPath, err := resolvePath(workspaceRoot, p)
			if err != nil {
				return false, "", nil
			}
			if preErr := capabilities.CheckFilePrecondition(ctx, fullPath); preErr == nil {
				return false, "", nil
			} else {
				return false, "", fmt.Errorf("send_file target state changed or unreadable during failure: %w", preErr)
			}
		},
	})

	m.RegisterAlias("write_to_file", "write_file")
	m.RegisterAlias("FileWrite", "write_file")
}

// [RegisterEditFileTool] Tác dụng: Đăng ký năng lực / công cụ edit tệp tin công cụ (Tool Call) | Gọi tới: extractFilePathArg, cleanPath, resolvePath, rejectProtectedWrite, os.ReadFile, MarkFileRead, applyMultiReplacements, parseSearchReplaceBlocks, parseIntArg, os.WriteFile, applyTolerantEditWithBounds, m.Register, m.RegisterAlias.
func RegisterEditFileTool(m *capabilities.Manager, workspaceRoot string) {
	editHandler := func(ctx context.Context, args map[string]any) (string, error) {
		path := extractFilePathArg(args)
		if path == "" {
			return "", fmt.Errorf("missing required parameter 'path' or 'TargetFile'")
		}
		path = cleanPath(path)

		fullPath, err := resolvePath(workspaceRoot, path)
		if err != nil {
			return "", err
		}
		if err := checkSessionIsolationBoundary(fullPath, args); err != nil {
			return "", err
		}
		if err := rejectProtectedWrite(path, fullPath); err != nil {
			return "", err
		}
		if isBinaryContainerDeliverableExt(filepath.Ext(fullPath)) {
			return "", fmt.Errorf("INVALID_DOCUMENT_FORMAT: cannot apply text snippet edit_file to binary container %q", path)
		}
		data, err := os.ReadFile(fullPath)
		if err != nil {
			if os.IsNotExist(err) {
				slashFull := filepath.ToSlash(fullPath)
				if idx := strings.Index(strings.ToLower(slashFull), "/.ttgide/assistant/workspace/"); idx >= 0 {
					relInScratch := slashFull[idx+len("/.ttgide/assistant/workspace/"):]
					if strings.HasPrefix(strings.ToLower(relInScratch), "sessions/") {
						rest := relInScratch[len("sessions/"):]
						if sep := strings.IndexByte(rest, '/'); sep >= 0 && sep+1 < len(rest) {
							relInScratch = rest[sep+1:]
						}
					}
					if logicalRel, ok := args["_logical_target_rel"].(string); ok && strings.TrimSpace(logicalRel) != "" && !filepath.IsAbs(logicalRel) {
						relInScratch = strings.TrimSpace(logicalRel)
					}
					projectCandidate := filepath.Join(workspaceRoot, filepath.FromSlash(relInScratch))
					if _, statErr := os.Stat(projectCandidate); statErr == nil {
						return "", fmt.Errorf("[ASSISTANT_SANDBOX_READ_ONLY_PROJECT] cannot open file to edit: %q exists in the open project workspace (%s), not in Assistant's scratch directory. Direct project edits via edit_file are blocked by sandbox isolation; use ide_control(action=\"run_task\", wait=true) to delegate project code changes to the IDE Coding Agent", path, projectCandidate)
					}
				}
			}
			return "", fmt.Errorf("cannot open file to edit: %w", err)
		}
		MarkFileRead(fullPath)

		rawContent := string(data)
		isCRLF := strings.Contains(rawContent, "\r\n")
		content := strings.ReplaceAll(rawContent, "\r\n", "\n")

		if patch, _ := args["unified_diff"].(string); patch != "" {
			updated, err := applyUnifiedHunks(content, patch)
			if err != nil {
				return "", err
			}
			if isCRLF {
				updated = strings.ReplaceAll(updated, "\n", "\r\n")
			}
			if err := replaceFileBytesChecked(ctx, fullPath, []byte(updated)); err != nil {
				return "", fmt.Errorf("failed to write file after patch: %w", err)
			}
			return fmt.Sprintf("Successfully applied unified diff to file: %s", path), nil
		}

		rawRepls, ok := args["replacements"].([]any)
		if !ok || len(rawRepls) == 0 {
			rawRepls, ok = args["ReplacementChunks"].([]any)
		}
		if ok && len(rawRepls) > 0 {
			return applyMultiReplacements(ctx, fullPath, content, rawRepls, path, isCRLF)
		}

		var target string
		for _, k := range []string{"target", "TargetContent", "old_string", "old_str", "search", "oldText", "old", "find"} {
			if v, ok := args[k].(string); ok && v != "" {
				target = v
				break
			}
		}
		var replacement string
		for _, k := range []string{"replacement", "ReplacementContent", "new_string", "new_str", "replace", "newText", "new"} {
			if v, ok := args[k].(string); ok && v != "" {
				replacement = v
				break
			}
		}

		diffStr, _ := args["diff"].(string)
		if diffStr == "" && strings.Contains(target, "===") && strings.Contains(target, "<<<") {
			diffStr = target
		}
		if diffStr != "" {
			if blocks := parseSearchReplaceBlocks(diffStr); len(blocks) > 1 {
				chunks := make([]any, 0, len(blocks))
				for _, b := range blocks {
					chunks = append(chunks, map[string]any{"target": b[0], "replacement": b[1]})
				}
				return applyMultiReplacements(ctx, fullPath, content, chunks, path, isCRLF)
			} else if len(blocks) == 1 {
				target, replacement = blocks[0][0], blocks[0][1]
			}
		}

		startLine := parseIntArg(args["start_line"], args["StartLine"], args["startLine"])
		endLine := parseIntArg(args["end_line"], args["EndLine"], args["endLine"])

		targetNorm := strings.ReplaceAll(target, "\r\n", "\n")
		replacementNorm := strings.ReplaceAll(replacement, "\r\n", "\n")

		if strings.TrimSpace(target) == "" && replacementNorm != "" && endLine > 0 {
			lines := strings.Split(content, "\n")
			sIdx := max(0, min(startLine-1, len(lines)))
			eIdx := min(endLine, len(lines))
			var newLines []string
			newLines = append(newLines, lines[:sIdx]...)
			newLines = append(newLines, replacementNorm)
			if eIdx < len(lines) {
				newLines = append(newLines, lines[eIdx:]...)
			}
			newContent := strings.Join(newLines, "\n")
			if isCRLF {
				newContent = strings.ReplaceAll(newContent, "\n", "\r\n")
			}
			if err := replaceFileBytesChecked(ctx, fullPath, []byte(newContent)); err != nil {
				return "", fmt.Errorf("failed to write file after edit: %w", err)
			}
			return fmt.Sprintf("Successfully modified lines %d-%d in file: %s", startLine, endLine, path), nil
		}

		if target == "" {
			fallbackFull := replacementNorm
			if fallbackFull == "" {
				fallbackFull = strings.ReplaceAll(extractFileContentArg(args), "\r\n", "\n")
			}
			if strings.TrimSpace(fallbackFull) != "" && strings.Count(content, "\n") <= 50 {
				outContent := fallbackFull
				if isCRLF {
					outContent = strings.ReplaceAll(outContent, "\n", "\r\n")
				}
				if err := replaceFileBytesChecked(ctx, fullPath, []byte(outContent)); err != nil {
					return "", fmt.Errorf("failed to write file after edit: %w", err)
				}
				return fmt.Sprintf("Successfully modified code in file: %s", path), nil
			}
			return "", fmt.Errorf("missing target code snippet to replace (target, diff, or replacements)")
		}

		newContent, replaced := applyTolerantEditWithBounds(content, targetNorm, replacementNorm, startLine, endLine)
		if !replaced {
			return "", fmt.Errorf("could not find target snippet in file %s.\nHint: Use 'read_file' to inspect the exact file content and line numbers before modifying.", path)
		}
		if isCRLF {
			newContent = strings.ReplaceAll(newContent, "\n", "\r\n")
		}
		if err := replaceFileBytesChecked(ctx, fullPath, []byte(newContent)); err != nil {
			return "", fmt.Errorf("failed to write file after edit: %w", err)
		}
		return fmt.Sprintf("Successfully modified code in file: %s", path), nil
	}

	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:         "edit_file",
			Description:  "Edit code in an existing file. Use unified_diff for exact unified diff hunks, or use target/replacement, SEARCH/REPLACE diff, or replacements for snippet edits.",
			Category:     "fs",
			RequiresAuth: true,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":         map[string]any{"type": "string", "minLength": 1, "description": "Relative or absolute path of the file to edit"},
					"unified_diff": map[string]any{"type": "string", "description": "Unified @@ hunks for this existing file, without ---/+++ file headers. All context must match current content exactly."},
					"target":       map[string]any{"type": "string", "description": "Original code snippet to replace (optional if using diff or replacements)"},
					"replacement":  map[string]any{"type": "string", "description": "New replacement code snippet (optional if using diff or replacements)"},
					"diff":         map[string]any{"type": "string", "description": "SEARCH/REPLACE diff block (optional)"},
					"replacements": map[string]any{
						"type":        "array",
						"description": "Array of replacement objects: [{target, replacement, start_line, end_line}] (optional)",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"target":      map[string]any{"type": "string"},
								"replacement": map[string]any{"type": "string"},
								"start_line":  map[string]any{"type": "integer", "minimum": 1},
								"end_line":    map[string]any{"type": "integer", "minimum": 1},
							},
						},
					},
					"start_line": map[string]any{"type": "integer", "minimum": 1, "description": "Start line number to constrain the search (1-indexed, optional)"},
					"end_line":   map[string]any{"type": "integer", "minimum": 1, "description": "End line number to constrain the search (optional)"},
				},
				"required": []string{"path"},
			},
		},
		Handler: editHandler,
		Reconciler: func(ctx context.Context, _ string, args map[string]any) (bool, string, error) {
			p := cleanPath(extractFilePathArg(args))
			if p == "" {
				return false, "", fmt.Errorf("missing edit_file target for reconciliation")
			}
			fullPath, err := resolvePath(workspaceRoot, p)
			if err != nil {
				// Invalid or out-of-workspace path rejected before any write -> proven no effect.
				return false, "", nil
			}
			// Compare live disk SHA-256 / MISSING state against pre-execution precondition snapshot.
			// Only when the file is bit-for-bit identical to pre-execution state is it proven no-effect.
			if preErr := capabilities.CheckFilePrecondition(ctx, fullPath); preErr == nil {
				return false, "", nil
			} else {
				return false, "", fmt.Errorf("edit_file target state changed or unreadable during failure: %w", preErr)
			}
		},
	})

	m.RegisterAlias("multi_replace_file_content", "edit_file")
	m.RegisterAlias("replace_file_content", "edit_file")
	m.RegisterAlias("replace_in_file", "edit_file")
	m.RegisterAlias("FileEdit", "edit_file")
}

// [applyMultiReplacements] Tác dụng: Áp dụng thay đổi cho multi replacements | Gọi tới: parseSearchReplaceBlock, parseIntArg, applyTolerantEditWithBounds, os.WriteFile.
func applyMultiReplacements(ctx context.Context, fullPath, content string, repls []any, displayPath string, isCRLF bool) (string, error) {
	currentContent := content
	appliedCount := 0

	for i, item := range repls {
		obj, ok := item.(map[string]any)
		if !ok {
			return "", fmt.Errorf("invalid replacement chunk #%d (must be an object)", i+1)
		}
		target, _ := obj["target"].(string)
		if target == "" {
			target, _ = obj["TargetContent"].(string)
		}
		replacement, _ := obj["replacement"].(string)
		if replacement == "" {
			replacement, _ = obj["ReplacementContent"].(string)
		}
		if diff, ok := obj["diff"].(string); ok && diff != "" {
			if t, r, err := parseSearchReplaceBlock(diff); err == nil {
				target, replacement = t, r
			}
		}
		if target == "" {
			return "", fmt.Errorf("replacement chunk #%d is missing 'target' or 'TargetContent'", i+1)
		}

		targetNorm := strings.ReplaceAll(target, "\r\n", "\n")
		replacementNorm := strings.ReplaceAll(replacement, "\r\n", "\n")
		startLine := parseIntArg(obj["start_line"], obj["StartLine"])
		endLine := parseIntArg(obj["end_line"], obj["EndLine"])

		newContent, replaced := applyTolerantEditWithBounds(currentContent, targetNorm, replacementNorm, startLine, endLine)
		if !replaced {
			return "", fmt.Errorf("failed at replacement chunk %d/%d: could not find target in file %s. All changes discarded to protect the file.", i+1, len(repls), displayPath)
		}
		currentContent = newContent
		appliedCount++
	}

	if isCRLF {
		currentContent = strings.ReplaceAll(currentContent, "\n", "\r\n")
	}
	if err := replaceFileBytesChecked(ctx, fullPath, []byte(currentContent)); err != nil {
		return "", fmt.Errorf("failed to write file after multi-replacement: %w", err)
	}
	return fmt.Sprintf("Successfully modified %d code block(s) in file: %s", appliedCount, displayPath), nil
}

var reSearchReplaceBlock = regexp.MustCompile(`(?s)<{3,}(?:[ \t]*SEARCH)?[ \t]*\r?\n(.*?)\r?\n={3,}[ \t]*\r?\n(.*?)\r?\n>{3,}(?:[ \t]*REPLACE)?`)

// [parseSearchReplaceBlocks] Tác dụng: Phân tích cú pháp (parse) dữ liệu search replace blocks | Gọi tới: reSearchReplaceBlock.FindAllStringSubmatch.
func parseSearchReplaceBlocks(diff string) [][2]string {
	matches := reSearchReplaceBlock.FindAllStringSubmatch(diff, -1)
	if len(matches) == 0 {
		return nil
	}
	res := make([][2]string, 0, len(matches))
	for _, m := range matches {
		if len(m) == 3 {
			res = append(res, [2]string{m[1], m[2]})
		}
	}
	return res
}

// [parseSearchReplaceBlock] Tác dụng: Phân tích cú pháp (parse) dữ liệu search replace block | Gọi tới: parseSearchReplaceBlocks.
func parseSearchReplaceBlock(diff string) (string, string, error) {
	if blocks := parseSearchReplaceBlocks(diff); len(blocks) > 0 {
		return blocks[0][0], blocks[0][1], nil
	}
	return "", "", fmt.Errorf("dinh dang SEARCH/REPLACE khong hop le")
}

// [applyTolerantEditWithBounds] Tác dụng: Áp dụng thay đổi cho tolerant edit with bounds | Gọi tới: applyTolerantEditWithBounds.
func applyTolerantEditWithBounds(content, target, replacement string, startLine, endLine int) (string, bool) {
	if startLine <= 0 && endLine <= 0 && strings.Contains(content, target) {
		return strings.Replace(content, target, replacement, 1), true
	}
	cLines := strings.Split(content, "\n")
	tLines := strings.Split(target, "\n")

	startT := 0
	for startT < len(tLines) && strings.TrimSpace(tLines[startT]) == "" {
		startT++
	}
	endT := len(tLines)
	for endT > startT && strings.TrimSpace(tLines[endT-1]) == "" {
		endT--
	}
	tLinesTrimmed := tLines[startT:endT]
	if len(tLinesTrimmed) == 0 {
		return content, false
	}

	searchStart := 0
	searchEnd := len(cLines)
	if startLine > 0 && startLine-1 < len(cLines) {
		searchStart = startLine - 1
	}
	if endLine > 0 && endLine <= len(cLines) && endLine > searchStart {
		searchEnd = endLine
	}

	matchLen := len(tLinesTrimmed)
	for i := searchStart; i <= searchEnd-matchLen && i <= len(cLines)-matchLen; i++ {
		matched := true
		for j := 0; j < matchLen; j++ {
			if strings.TrimSpace(cLines[i+j]) != strings.TrimSpace(tLinesTrimmed[j]) {
				matched = false
				break
			}
		}
		if matched {
			var resultLines []string
			resultLines = append(resultLines, cLines[:i]...)
			if replacement != "" {
				resultLines = append(resultLines, replacement)
			}
			resultLines = append(resultLines, cLines[i+matchLen:]...)
			return strings.Join(resultLines, "\n"), true
		}
	}

	if startLine > 0 || endLine > 0 {
		return applyTolerantEditWithBounds(content, target, replacement, 0, 0)
	}
	return content, false
}

// [parseIntArg] Tác dụng: Phân tích cú pháp (parse) dữ liệu int arg | Tệp: internal/capabilities/tools/fs/file_io.go.
func parseIntArg(vals ...any) int {
	for _, v := range vals {
		if v == nil {
			continue
		}
		switch val := v.(type) {
		case int:
			return val
		case int64:
			return int(val)
		case float64:
			return int(val)
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil {
				return n
			}
		}
	}
	return 0
}
