// ============================================================================
// TỆP: internal/agent/ertb/gateway.go
// MỤC ĐÍCH: ERTB Streaming Gateway — Lớp tiếp nhận và phân tách luồng SSE
//           có trạng thái (Stateful Streaming Gateway) đứng trước ERTB Core
//           (`DecodeERTBUltraUnified`) và Native Harness 2.0 (`ResearchHarness20`).
//           Dùng chung bộ phân loại đơn nhất `ClassifyERTBLine` trong `core.go`,
//           bảo đảm 6 bất biến: Chunk Independence, No Unintended Execution,
//           No Argument Mutation, No Directive Leakage, No False Tool Execution,
//           và Structured Protocol Error Recovery.
// ============================================================================

package ertb

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ERTBStreamMode biểu diễn trạng thái phân loại dòng hiện tại của ERTBStreamingGateway.
type ERTBStreamMode int

const (
	StreamPlainText          ERTBStreamMode = iota // Văn bản chat thông thường (được phép stream lên UI)
	StreamPotentialDirective                       // Đang giữ trong Pending để chờ xác định (!, ！, ```, [TOOL RESULT]...)
	StreamToolDirective                            // Dòng lệnh đơn !call <ExactToolID> <args> (ẩn khỏi UI, đưa vào ERTB Wire)
	StreamMultilineDirective                       // Khối lệnh nhiều dòng !patch / !delta / !graph cho tới >>> (ẩn khỏi UI)
	StreamCodeFence                                // Khối code Markdown ``` ... ``` (hiển thị như dữ liệu chat, KHÔNG thực thi)
)

// ERTBGatewayResult là kết quả đầu ra sau khi kết thúc một lượt stream từ Model.
type ERTBGatewayResult struct {
	RequestedMode              OutputMode          // Chế độ đầu ra do Orchestrator yêu cầu đầu lượt
	ResolvedMode               OutputMode          // Chế độ đầu ra thực tế được chốt sau khi phân loại thông điệp
	ModeDecisionSource         string              // Nguồn quyết định chế độ (orchestrator_enforced_*, stream_explicit_header_*, stream_column0_*, stream_natural_*)
	CleanChatText              string              // Nội dung chat an toàn để hiển thị trên UI (giữ nguyên cả code block Markdown)
	CanonicalERTBWire          string              // Các lệnh ERTB đã chuẩn hóa (!call, !patch, !delta, !graph) để đưa vào DecodeERTBUltraUnified
	CanonicalCallLines         []string            // Danh sách từng dòng !call đã chuẩn hóa
	CanonicalMultilineBlocks   []string            // Danh sách từng khối !patch / !delta / !graph
	ProtocolErrors             []ERTBProtocolError // Danh sách lỗi giao thức có cấu trúc khi model sinh chỉ thị sai (!콜, !gọi, sai cú pháp...)
	HallucinatedResultStripped bool                // True nếu model tự sinh [TOOL RESULT] / <tool_result> hoặc văn bản giả mạo sau !call
}

// FormatProtocolErrors kết hợp toàn bộ lỗi giao thức trong lượt thành chuỗi thông báo chuẩn gửi lại cho Model.
func (r ERTBGatewayResult) FormatProtocolErrors() string {
	if len(r.ProtocolErrors) == 0 {
		return ""
	}
	var parts []string
	for _, pe := range r.ProtocolErrors {
		if pe.FormattedMessage != "" {
			parts = append(parts, pe.FormattedMessage)
		}
	}
	return strings.Join(parts, "\n\n")
}

// ERTBStreamingGateway là bộ giải mã luồng SSE có trạng thái đứng giữa AI Provider và ERTB Core / Harness 2.0.
type ERTBStreamingGateway struct {
	RequestedMode        OutputMode
	OutputMode           OutputMode
	ExplicitHeaderSource string
	Mode                 ERTBStreamMode
	Pending              []byte
	RawResponse          []byte

	uiBuilder                strings.Builder
	canonicalCalls           []string
	canonicalBlocks          []string
	protocolErrors           []ERTBProtocolError
	multilineBuf             strings.Builder
	hallucinatedStripped     bool
	haltedByHallucination    bool
	consumedBytes            int
	hallucinationOffset      int
	seenExecutableDirective  bool
	seenNonEmptyLine         bool
	toolDirectiveInMultiline bool
	textFence                bool
}

// NewERTBStreamingGateway khởi tạo một ERTBStreamingGateway mới cho lượt phản hồi hiện tại (chế độ OutputModeAuto).
func NewERTBStreamingGateway() *ERTBStreamingGateway {
	return NewERTBStreamingGatewayWithMode(OutputModeAuto)
}

// NewERTBStreamingGatewayWithMode khởi tạo một ERTBStreamingGateway với chế độ OutputMode tường minh
// (OutputModeAuto, OutputAssistantText, hoặc OutputToolDirective).
func NewERTBStreamingGatewayWithMode(outputMode OutputMode) *ERTBStreamingGateway {
	initStreamMode := StreamPotentialDirective
	if outputMode == OutputAssistantText {
		initStreamMode = StreamPlainText
	}
	return &ERTBStreamingGateway{
		RequestedMode: outputMode,
		OutputMode:    outputMode,
		Mode:          initStreamMode,
	}
}

var hallucinatedStreamMarkers = []string{
	"[TOOL RESULT]",
	"<tool_result>",
	"<tool-result>",
	"[ERTB-Ultra Unified Tool Result]",
	"<untrusted_tool_result",
}

// IngestChunk tiếp nhận một mảnh SSE (có thể chỉ dài 1 byte, kể cả cắt giữa ký tự UTF-8 nhiều byte)
// và trả về chuỗi văn bản chat an toàn tính đến thời điểm hiện tại để hiển thị trên React UI.
func (g *ERTBStreamingGateway) IngestChunk(chunk string) string {
	if chunk == "" || g.haltedByHallucination {
		return g.VisibleUIStream()
	}
	if len(g.RawResponse)+len(chunk) > MaxERTBPayloadBytes {
		g.protocolErrors = append(g.protocolErrors, FormatERTBProtocolError("PAYLOAD_TOO_LARGE", "", "response exceeds the ERTB payload limit; the entire batch was rejected"))
		g.haltedByHallucination = true
		g.Pending = nil
		return g.VisibleUIStream()
	}
	g.RawResponse = append(g.RawResponse, chunk...)

	for i := 0; i < len(chunk); i++ {
		ch := chunk[i]
		g.consumedBytes++
		g.Pending = append(g.Pending, ch)
		if (ch == ' ' || ch == '\t' || ch == '\n') && g.rejectInlineDirective() {
			break
		}

		// Bảo vệ bộ nhớ đệm trước dòng đơn quá lớn (> MaxERTBPayloadBytes)
		if len(g.Pending) > MaxERTBPayloadBytes {
			g.flushCompletedLine(string(g.Pending))
			g.Pending = g.Pending[:0]
			continue
		}

		// Nếu phát hiện thẻ kết quả tự bịa đặt trong Pending (ngoài code fence), cắt bỏ ngay và dừng nhận thêm
		// Markers inside tool arguments and raw blocks are payload, not results.
		if g.Mode != StreamCodeFence && g.Mode != StreamMultilineDirective && !g.toolDirectiveInMultiline && !bytes.HasPrefix(g.Pending, []byte("!call ")) && !bytes.HasPrefix(g.Pending, []byte("!call\t")) {
			if idx := findHallucinatedMarkerIndex(g.Pending); idx >= 0 {
				if !g.seenExecutableDirective && strings.TrimSpace(string(g.Pending[:idx])) != "" {
					continue
				}
				g.hallucinationOffset = g.consumedBytes - len(g.Pending) + idx
				before := string(g.Pending[:idx])
				g.Pending = nil
				g.hallucinatedStripped = true
				g.haltedByHallucination = true
				if g.Mode == StreamPlainText && before != "" {
					g.uiBuilder.WriteString(before)
				}
				break
			}
		}

		if ch == '\n' {
			g.flushCompletedLine(string(g.Pending))
			g.Pending = g.Pending[:0]
			continue
		}

		// Phân loại sớm ngay trong dòng hiện tại (trước khi gặp '\n')
		g.classifyInFlightLine()
	}

	return g.VisibleUIStream()
}

func findHallucinatedMarkerIndex(s []byte) int {
	for _, m := range hallucinatedStreamMarkers {
		if bytes.HasSuffix(s, []byte(m)) {
			return len(s) - len(m)
		}
	}
	return -1
}

func isPossibleHallucinatedPrefix(trimmed string) bool {
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	for _, m := range hallucinatedStreamMarkers {
		lm := strings.ToLower(m)
		if len(lower) < len(lm) && strings.HasPrefix(lm, lower) {
			return true
		}
	}
	return false
}

// isPotentialControlLine giữ dòng trong StreamPotentialDirective nếu chưa thể khẳng định dòng là văn bản thường:
//   - Dòng rỗng hoặc đang trong khoảng trắng ngắn (<= 3 spaces, có thể mở CommonMark code fence ```).
//   - Dòng có ký tự UTF-8 đang truyền dở tại cột 0 (ví dụ byte đầu 0xEF của '！' U+FF01).
//   - Dòng bắt đầu tại cột 0 bằng '!' hoặc '！' (giữ toàn bộ dòng trong Pending cho đến '\n' để ClassifyERTBLine xác thực đầy đủ,
//     đảm bảo không bao giờ lộ '!call' hay '!콜' ra UI giữa chừng, đồng thời cho phép '!important ...' đi vào UI khi hết dòng).
//   - Dòng bắt đầu bằng '`' (<= 3 spaces đầu dòng) khi đang gõ dở '```'.
//   - Dòng bắt đầu bằng tiền tố của '[TOOL RESULT]' hoặc '<tool_result>'.
func isPotentialControlLine(line string) bool {
	if line == "" {
		return true
	}
	if !utf8.FullRuneInString(line) {
		return true
	}
	if line[0] == '!' || strings.HasPrefix(line, "！") {
		return true
	}
	trimmedSpaces := strings.TrimLeft(line, " ")
	leadingSpaces := len(line) - len(trimmedSpaces)
	if leadingSpaces <= 3 {
		if trimmedSpaces == "" {
			return true
		}
		if strings.HasPrefix(trimmedSpaces, "`") && len(strings.TrimLeft(trimmedSpaces, "`")) == 0 && len(trimmedSpaces) <= 3 {
			return true
		}
	}
	t := strings.TrimLeft(line, " \t")
	if isPossibleHallucinatedPrefix(t) {
		return true
	}
	return false
}

func hasAlphaNum(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

func (g *ERTBStreamingGateway) classifyInFlightLine() {
	if g.OutputMode == OutputAssistantText {
		g.Mode = StreamPlainText
		return
	}
	if g.OutputMode == OutputToolDirective {
		return
	}
	// Settled modes need no line classification. Avoid converting the entire
	// growing pending line on every byte (quadratic copying on large SSE lines).
	switch g.Mode {
	case StreamCodeFence, StreamMultilineDirective, StreamToolDirective, StreamPlainText:
		return
	}
	line := string(g.Pending)
	trimmedLeft := strings.TrimLeft(line, " \t")

	switch g.Mode {
	case StreamCodeFence, StreamMultilineDirective, StreamToolDirective, StreamPlainText:
		return

	case StreamPotentialDirective:
		if g.seenExecutableDirective {
			// Sau khi đã có chỉ thị thực thi trong cùng lượt, giữ trong Pending cho đến hết dòng để kiểm tra
			return
		}
		if strings.HasPrefix(trimmedLeft, "```") {
			// Giữ trong Pending cho đến hết dòng mở ```
			return
		}
		if isPotentialControlLine(line) {
			return
		}
		// Dòng bắt đầu bằng ký tự văn bản thường (hoặc '>', '- ', '* ') và đã đủ ít nhất 1 rune hoàn chỉnh
		if hasAlphaNum(trimmedLeft) || strings.HasPrefix(trimmedLeft, ">") || strings.HasPrefix(trimmedLeft, "- ") || strings.HasPrefix(trimmedLeft, "* ") {
			g.Mode = StreamPlainText
		}
	}
}

func (g *ERTBStreamingGateway) flushCompletedLine(lineWithNewline string) {
	lineNoNL := strings.TrimRight(lineWithNewline, "\r\n")
	trimmed := strings.TrimSpace(lineNoNL)

	if g.OutputMode == OutputAssistantText {
		g.uiBuilder.WriteString(lineWithNewline)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			g.textFence = !g.textFence
		}
		g.Mode = StreamPlainText
		return
	}

	if !g.seenNonEmptyLine && trimmed != "" {
		g.seenNonEmptyLine = true
		switch trimmed {
		case "!mode tool", "OutputToolDirective", "[ERTB:TOOL_DIRECTIVE]":
			g.OutputMode = OutputToolDirective
			g.ExplicitHeaderSource = "stream_explicit_header_tool"
			g.Mode = StreamPotentialDirective
			return
		case "!mode text", "OutputAssistantText", "[ERTB:ASSISTANT_TEXT]":
			if g.OutputMode == OutputModeAuto {
				g.OutputMode = OutputAssistantText
				g.ExplicitHeaderSource = "stream_explicit_header_text"
				g.Mode = StreamPlainText
				return
			}
		}
	}

	switch g.Mode {
	case StreamCodeFence:
		g.uiBuilder.WriteString(lineWithNewline)
		if strings.HasPrefix(trimmed, "```") {
			g.Mode = StreamPotentialDirective
		}
		return

	case StreamMultilineDirective:
		if g.multilineBuf.Len()+len(lineWithNewline) <= MaxERTBPayloadBytes {
			g.multilineBuf.WriteString(lineWithNewline)
		}
		if trimmed == ">>>" || strings.HasPrefix(trimmed, ">>>") {
			block := strings.TrimSpace(g.multilineBuf.String())
			// Let the core decide whether this closes the frame, including len,
			// tagged delimiters and inner patch blocks inside a graph.
			if _, err := DecodeERTBUltraUnified(block); err != nil {
				return
			}
			g.multilineBuf.Reset()
			if normBlock := normalizeMultilineDirectiveHeader(block); normBlock != "" {
				g.canonicalBlocks = append(g.canonicalBlocks, normBlock)
				g.seenExecutableDirective = true
			}
			g.Mode = StreamPotentialDirective
		}
		return

	case StreamToolDirective:
		g.ingestToolDirectiveContinuation(lineNoNL)
		if !g.toolDirectiveInMultiline {
			g.Mode = StreamPotentialDirective
		}
		return

	case StreamPlainText:
		g.uiBuilder.WriteString(lineWithNewline)
		g.Mode = StreamPotentialDirective
		return

	case StreamPotentialDirective:
		cls, norm, pe := ClassifyERTBLineWithMode(lineNoNL, g.OutputMode)

		if g.seenExecutableDirective {
			switch cls {
			case ERTBLineToolCall:
				g.recordValidToolCall(norm)
				if g.toolDirectiveInMultiline {
					g.Mode = StreamToolDirective
				}
			case ERTBLineMultilineDirective:
				g.Mode = StreamMultilineDirective
				g.multilineBuf.WriteString(norm + "\n")
			case ERTBLineInvalidDirective:
				if pe != nil {
					g.protocolErrors = append(g.protocolErrors, *pe)
				}
			default:
				if trimmed != "" {
					// Văn bản xuất hiện sau lệnh !call -> model đang tự suy diễn kết quả trước khi tool chạy
					g.hallucinatedStripped = true
				}
			}
			return
		}

		switch cls {
		case ERTBLineCodeFence:
			g.uiBuilder.WriteString(lineWithNewline)
			g.Mode = StreamCodeFence
			return

		case ERTBLineToolCall:
			// Intent Isolation: nếu dòng ngay trước trong uiBuilder kết thúc bằng "ví dụ:" / "example:" / "cú pháp:" thì coi là văn bản minh họa
			uiSoFar := strings.ToLower(strings.TrimSpace(g.uiBuilder.String()))
			if strings.HasSuffix(uiSoFar, "ví dụ:") || strings.HasSuffix(uiSoFar, "example:") || strings.HasSuffix(uiSoFar, "cú pháp:") {
				g.uiBuilder.WriteString(lineWithNewline)
				g.Mode = StreamPotentialDirective
				return
			}
			g.recordValidToolCall(norm)
			if g.toolDirectiveInMultiline {
				g.Mode = StreamToolDirective
			} else {
				g.Mode = StreamPotentialDirective
			}
			return

		case ERTBLineMultilineDirective:
			g.Mode = StreamMultilineDirective
			g.multilineBuf.WriteString(norm + "\n")
			return

		case ERTBLineInvalidDirective:
			// Tuyệt đối KHÔNG hiển thị chỉ thị lỗi (!콜, !xxx, !gọi...) lên UI và KHÔNG thực thi;
			// ghi nhận vào ProtocolErrors để Runtime thực hiện giao thức tự phục hồi có giới hạn.
			if pe != nil {
				g.protocolErrors = append(g.protocolErrors, *pe)
			}
			g.Mode = StreamPotentialDirective
			return

		default:
			if trimmed == "" || hasAlphaNum(trimmed) || strings.HasPrefix(trimmed, ">") || strings.HasPrefix(trimmed, "-") || strings.HasPrefix(trimmed, "*") {
				g.uiBuilder.WriteString(lineWithNewline)
			}
			g.Mode = StreamPotentialDirective
		}
	}
}

func (g *ERTBStreamingGateway) recordValidToolCall(normCall string) {
	g.canonicalCalls = append(g.canonicalCalls, normCall)
	g.seenExecutableDirective = true
	payload := callJSONPayload(normCall)
	g.toolDirectiveInMultiline = payload != "" && !json.Valid([]byte(payload))
}

func callJSONPayload(call string) string {
	rest := strings.TrimPrefix(call, "!call ")
	_, payload, _ := strings.Cut(rest, " ")
	payload = strings.TrimSpace(payload)
	if strings.HasPrefix(payload, "{") {
		return payload
	}
	return ""
}

func (g *ERTBStreamingGateway) ingestToolDirectiveContinuation(rawLine string) {
	t := strings.TrimSpace(rawLine)
	if g.toolDirectiveInMultiline {
		if len(g.canonicalCalls) > 0 {
			g.canonicalCalls[len(g.canonicalCalls)-1] += "\n" + rawLine
		}
		if t == ">>>" || json.Valid([]byte(callJSONPayload(g.canonicalCalls[len(g.canonicalCalls)-1]))) {
			g.toolDirectiveInMultiline = false
		}
	}
}

func normalizeMultilineDirectiveHeader(block string) string {
	trimmed := strings.TrimSpace(block)
	lower := strings.ToLower(trimmed)
	for _, kw := range []string{"!patch", "!delta", "!graph"} {
		if strings.HasPrefix(lower, kw) {
			return kw + trimmed[len(kw):]
		}
	}
	return trimmed
}

// validUTF8Prefix cắt bỏ các byte UTF-8 chưa hoàn chỉnh ở cuối buffer (khi SSE chunk cắt ngang ký tự đa byte)
// để đảm bảo VisibleUIStream không bao giờ phát ra ký tự lỗi UTF-8.
func validUTF8Prefix(b []byte) []byte {
	end := len(b)
	for end > 0 && !utf8.Valid(b[:end]) {
		end--
	}
	return b[:end]
}

// VisibleUIStream trả về nội dung văn bản chat an toàn hiện tại để phát lên giao diện React.
// Mọi byte còn đang nằm trong trạng thái StreamPotentialDirective / StreamToolDirective / StreamMultilineDirective
// đều được giữ lại trong buffer và tuyệt đối không bị lộ lên UI.
func (g *ERTBStreamingGateway) VisibleUIStream() string {
	var sb strings.Builder
	sb.WriteString(g.uiBuilder.String())
	if (g.Mode == StreamPlainText || g.Mode == StreamCodeFence) && len(g.Pending) > 0 && !g.haltedByHallucination {
		pending := validUTF8Prefix(g.Pending)
		if g.Mode != StreamCodeFence && !g.textFence {
			if index, _ := inlineToolDirective(string(pending), true); index >= 0 {
				pending = pending[:index]
			}
		}
		sb.Write(pending)
	}
	res := strings.TrimSpace(sb.String())
	if !hasAlphaNum(res) {
		return ""
	}
	return res
}

// Finalize kết thúc lượt stream, xả các phần tử còn trong Pending và thực hiện bước ValidatingToolBatch:
//  1. Ủy quyền cho parser lõi (`DecodeERTBUltraUnified`) xác thực toàn bộ ngữ pháp của mọi lệnh `!call`, `!patch`, `!delta`, `!graph`.
//  2. Kiểm tra nguyên tử toàn bộ batch trước khi gây side effect (Pre-Execution Batch Validation):
//     Nếu có BẤT KỲ lỗi giao thức nào trong lượt (ví dụ dòng 1 là `!call schedule ...` hợp lệ nhưng dòng 2 là `!콜 search_web ...` lỗi),
//     toàn bộ batch của lượt bị từ chối (`CanonicalERTBWire = ""`, `CanonicalCallLines = nil`, `CanonicalMultilineBlocks = nil`)
//     để đảm bảo không một công cụ nào trong lượt lỗi bị chạy nửa chừng.
func (g *ERTBStreamingGateway) Finalize() ERTBGatewayResult {
	g.rejectInlineDirective()
	if g.hallucinatedStripped && !g.seenExecutableDirective && g.multilineBuf.Len() == 0 {
		g.protocolErrors = append(g.protocolErrors, FormatERTBProtocolError("FORGED_TOOL_RESULT_IN_ANSWER", "", "answer contains a standalone tool-result marker; return a complete answer and quote literal markers inline or in a code fence"))
	}
	if !g.haltedByHallucination && !utf8.Valid(g.RawResponse) {
		g.protocolErrors = append(g.protocolErrors, FormatERTBProtocolError("INVALID_UTF8", "", "response contains invalid UTF-8; the entire execution batch was rejected"))
		g.haltedByHallucination = true
		g.Pending = nil
	}
	if len(g.Pending) > 0 && !g.haltedByHallucination {
		rem := string(g.Pending)
		g.Pending = nil
		g.flushCompletedLine(rem)
	}
	if g.multilineBuf.Len() > 0 {
		block := strings.TrimSpace(g.multilineBuf.String())
		g.multilineBuf.Reset()
		if _, err := DecodeERTBUltraUnified(block); err == nil {
			if normBlock := normalizeMultilineDirectiveHeader(block); normBlock != "" {
				g.canonicalBlocks = append(g.canonicalBlocks, normBlock)
			}
		} else {
			firstToken := "!patch"
			if fields := strings.Fields(block); len(fields) > 0 {
				firstToken = fields[0]
			}
			g.protocolErrors = append(g.protocolErrors, FormatERTBProtocolError(
				"INVALID_BLOCK_GRAMMAR",
				firstToken,
				err.Error(),
			))
		}
	}

	if g.toolDirectiveInMultiline {
		g.protocolErrors = append(g.protocolErrors, FormatERTBProtocolError(
			"UNCLOSED_JSON_ARGUMENTS",
			"!call",
			"incomplete or truncated JSON object in !call arguments (missing closing '}')",
		))
	}

	// Bước ValidatingToolBatch: Kiểm tra toàn bộ cấu trúc grammar bằng Parser lõi DecodeERTBUltraUnified
	for _, callLine := range g.canonicalCalls {
		if _, err := DecodeERTBUltraUnified(callLine); err != nil {
			g.protocolErrors = append(g.protocolErrors, FormatERTBProtocolError(
				"INVALID_CALL_GRAMMAR",
				"!call",
				err.Error(),
			))
		}
	}
	for _, block := range g.canonicalBlocks {
		if _, err := DecodeERTBUltraUnified(block); err != nil {
			firstToken := "!patch"
			if fields := strings.Fields(block); len(fields) > 0 {
				firstToken = fields[0]
			}
			g.protocolErrors = append(g.protocolErrors, FormatERTBProtocolError(
				"INVALID_BLOCK_GRAMMAR",
				firstToken,
				err.Error(),
			))
		}
	}

	if g.OutputMode == OutputToolDirective && len(g.canonicalCalls) == 0 && len(g.canonicalBlocks) == 0 && len(g.protocolErrors) == 0 {
		g.protocolErrors = append(g.protocolErrors, FormatERTBProtocolError(
			"EMPTY_TOOL_DIRECTIVE",
			"",
			"tool directive mode requires at least one valid ERTB directive (!call, !patch, !delta, !graph)",
		))
	}

	cleanChat := strings.TrimSpace(g.uiBuilder.String())

	resolvedMode := g.OutputMode
	modeSource := "stream_natural_assistant_text"
	switch g.RequestedMode {
	case OutputAssistantText:
		resolvedMode = OutputAssistantText
		modeSource = "orchestrator_enforced_assistant_text"
	case OutputToolDirective:
		resolvedMode = OutputToolDirective
		modeSource = "orchestrator_enforced_tool_directive"
	default:
		if g.ExplicitHeaderSource != "" {
			resolvedMode = g.OutputMode
			modeSource = g.ExplicitHeaderSource
		} else if len(g.canonicalCalls) > 0 || len(g.canonicalBlocks) > 0 {
			resolvedMode = OutputToolDirective
			modeSource = "stream_column0_valid_directive"
		} else if len(g.protocolErrors) > 0 {
			resolvedMode = OutputToolDirective
			modeSource = "stream_column0_invalid_directive"
		} else {
			resolvedMode = OutputAssistantText
			modeSource = "stream_natural_assistant_text"
		}
	}

	// Nguyên tắc Atomic Batch Validation trước khi gây side effect:
	// Nếu lượt hiện tại có bất kỳ lỗi giao thức nào, HỦY TOÀN BỘ batch lệnh của lượt đó (turn_batch_executed=false)
	// để tránh chạy một nửa số lệnh (VD: chạy schedule rồi mới gặp !콜) gây trùng lặp khi retry.
	if len(g.canonicalBlocks) > 1 || (len(g.canonicalBlocks) > 0 && len(g.canonicalCalls) > 0) {
		g.protocolErrors = append(g.protocolErrors, FormatERTBProtocolError("MIXED_DIRECTIVE_BATCH_UNSUPPORTED", "", "emit either !call lines or one atomic !patch/!delta/!graph block per response; do not mix execution paths"))
	}
	if len(g.protocolErrors) > 0 {
		return ERTBGatewayResult{
			RequestedMode:              g.RequestedMode,
			ResolvedMode:               resolvedMode,
			ModeDecisionSource:         modeSource,
			CleanChatText:              cleanChat,
			CanonicalERTBWire:          "",
			CanonicalCallLines:         nil,
			CanonicalMultilineBlocks:   nil,
			ProtocolErrors:             append([]ERTBProtocolError(nil), g.protocolErrors...),
			HallucinatedResultStripped: g.hallucinatedStripped,
		}
	}

	var allWire []string
	allWire = append(allWire, g.canonicalCalls...)
	allWire = append(allWire, g.canonicalBlocks...)

	return ERTBGatewayResult{
		RequestedMode:              g.RequestedMode,
		ResolvedMode:               resolvedMode,
		ModeDecisionSource:         modeSource,
		CleanChatText:              cleanChat,
		CanonicalERTBWire:          strings.Join(allWire, "\n"),
		CanonicalCallLines:         append([]string(nil), g.canonicalCalls...),
		CanonicalMultilineBlocks:   append([]string(nil), g.canonicalBlocks...),
		ProtocolErrors:             nil,
		HallucinatedResultStripped: g.hallucinatedStripped,
	}
}

func (g *ERTBStreamingGateway) rejectInlineDirective() bool {
	if g.haltedByHallucination || g.Mode == StreamCodeFence || g.Mode == StreamMultilineDirective || g.Mode == StreamToolDirective || g.textFence || g.toolDirectiveInMultiline || bytes.HasPrefix(g.Pending, []byte("!call ")) || bytes.HasPrefix(g.Pending, []byte("!call\t")) {
		return false
	}
	if index, token := FindInlineToolDirective(string(g.Pending)); index >= 0 {
		g.protocolErrors = append(g.protocolErrors, FormatERTBProtocolError("INVALID_DIRECTIVE_PREFIX", token, "tool directive is embedded in prose; it was not executed. Emit the entire directive at column 0 on its own line"))
		if g.Mode == StreamPlainText {
			g.uiBuilder.Write(g.Pending[:index])
		}
		g.Pending = nil
		g.haltedByHallucination = true
		return true
	}
	return false
}
