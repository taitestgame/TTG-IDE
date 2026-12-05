package agent

import (
	"strings"

	"ttgide/internal/agent/ertb"
)

func ExtractCleanERTBWireBlock(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	gw := ertb.NewERTBStreamingGateway()
	gw.IngestChunk(raw)
	res := gw.Finalize()
	if len(res.CanonicalMultilineBlocks) > 0 {
		return strings.Join(res.CanonicalMultilineBlocks, "\n")
	}
	return ""
}

// StripERTBWireBlocksFromChatText loại bỏ khối `!delta ... >>>`, `!patch ... >>>`, `!graph ... >>>` khỏi văn bản hiển thị
// nhưng vẫn giữ nguyên các khối code Markdown thông thường.
func StripERTBWireBlocksFromChatText(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return raw
	}
	gw := ertb.NewERTBStreamingGateway()
	gw.IngestChunk(raw)
	res := gw.Finalize()
	if len(res.CanonicalMultilineBlocks) == 0 && len(res.CanonicalCallLines) == 0 {
		return raw
	}
	return res.CleanChatText
}
