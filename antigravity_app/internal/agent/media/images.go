// ============================================================================
// TỆP: internal/agent/media/images.go
// MỤC ĐÍCH: Chuẩn hóa và thu nhỏ kích thước ảnh đính kèm trước khi gửi lên LLM
//           nhằm tiết kiệm băng thông và tránh lỗi vượt dung lượng payload.
// ============================================================================

package media

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/jpeg"
	"strings"
)

// Proactive image normalization thresholds. An image inside these limits is
// sent byte-for-byte; anything larger is downscaled before the request so a
// provider never has to reject the payload first.
const (
	proactiveImageMaxDimension = 1600
	proactiveImageMaxBytes     = 4 << 20 // 4 MiB of decoded image bytes
)

// NormalizeMessagesImages applies the proactive thresholds to every data-URI
// image in the conversation. It is the pre-request counterpart to
// ShrinkMessagesImages, which only runs after a provider rejects a payload.
// [NormalizeMessagesImages] Tác dụng: Chuẩn hóa dữ liệu danh sách tin nhắn danh sách hình ảnh | Gọi tới: shrinkMessagesImages.
func NormalizeMessagesImages(messages []map[string]any) []map[string]any {
	return shrinkMessagesImages(messages, proactiveImageMaxDimension, 85, proactiveImageMaxBytes)
}

// ShrinkMessagesImages downscales data-URI images already present in the
// conversation so a provider that rejected an oversized payload gets one
// smaller retry. Remote http(s) sources are left untouched: their bytes are
// not ours to rewrite, and the adapter streams them unchanged.
//
// It returns a new slice; the caller's history is not mutated in place when no
// image needed shrinking.
// [ShrinkMessagesImages] Tác dụng: Xử lý nghiệp vụ shrink danh sách tin nhắn danh sách hình ảnh | Gọi tới: shrinkMessagesImages.
func ShrinkMessagesImages(messages []map[string]any, maxDimension, quality int) []map[string]any {
	if maxDimension <= 0 {
		maxDimension = 1200
	}
	if quality < 1 || quality > 100 {
		quality = 75
	}
	return shrinkMessagesImages(messages, maxDimension, quality, 1<<20)
}

// [shrinkMessagesImages] Tác dụng: Xử lý nghiệp vụ shrink danh sách tin nhắn danh sách hình ảnh | Gọi tới: Blocks, ImageSource, shrinkDataURLImage, copyBlock.
func shrinkMessagesImages(messages []map[string]any, maxDimension, quality, maxBytes int) []map[string]any {
	out := make([]map[string]any, len(messages))
	for i, message := range messages {
		blocks, ok := Blocks(message["content"])
		if !ok || len(blocks) == 0 {
			out[i] = message
			continue
		}
		changed := false
		resized := make([]map[string]any, len(blocks))
		for j, block := range blocks {
			resized[j] = block
			if block["type"] != "image_url" {
				continue
			}
			source := ImageSource(block)
			if source == "" {
				continue
			}
			shrunk, didShrink := shrinkDataURLImage(source, maxDimension, quality, maxBytes)
			if !didShrink {
				continue
			}
			next := copyBlock(block)
			switch imageValue := block["image_url"].(type) {
			case map[string]any:
				urlValue := copyBlock(imageValue)
				urlValue["url"] = shrunk
				next["image_url"] = urlValue
			default:
				next["image_url"] = shrunk
			}
			resized[j] = next
			changed = true
		}
		if !changed {
			out[i] = message
			continue
		}
		copied := make(map[string]any, len(message))
		for key, value := range message {
			copied[key] = value
		}
		// Preserve the container type the adapters already type-switch on.
		if _, wasAnySlice := message["content"].([]any); wasAnySlice {
			asAny := make([]any, len(resized))
			for k, block := range resized {
				asAny[k] = block
			}
			copied["content"] = asAny
		} else {
			copied["content"] = resized
		}
		out[i] = copied
	}
	return out
}

// [copyBlock] Tác dụng: Xử lý nghiệp vụ copy block | Tệp: internal/agent/media/images.go.
func copyBlock(block map[string]any) map[string]any {
	copied := make(map[string]any, len(block))
	for key, value := range block {
		copied[key] = value
	}
	return copied
}

// shrinkDataURLImage decodes a base64 image/png or image/jpeg data URI,
// downscales it to fit maxDimension, and re-encodes it as JPEG at quality.
// It reports false for anything it cannot safely rewrite.
// [shrinkDataURLImage] Tác dụng: Xử lý nghiệp vụ shrink data url hình ảnh | Gọi tới: DecodeString, image.Decode, decoded.Bounds, bounds.Dx, bounds.Dy, nearestNeighbor, jpeg.Encode, buf.Len, EncodeToString.
func shrinkDataURLImage(source string, maxDimension, quality, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	lower := strings.ToLower(source)
	if !strings.HasPrefix(lower, "data:") {
		return "", false
	}
	comma := strings.IndexByte(source, ',')
	if comma < 0 {
		return "", false
	}
	header := lower[len("data:"):comma]
	if !strings.Contains(header, ";base64") {
		return "", false
	}
	mimeType := strings.TrimSuffix(header, ";base64")
	if mimeType != "image/png" && mimeType != "image/jpeg" && mimeType != "image/jpg" {
		return "", false
	}
	raw, err := base64.StdEncoding.DecodeString(source[comma+1:])
	if err != nil || len(raw) == 0 {
		return "", false
	}
	decoded, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return "", false
	}
	bounds := decoded.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width <= 0 || height <= 0 {
		return "", false
	}
	needsScale := width > maxDimension || height > maxDimension
	// An image already inside both limits gains nothing from a lossy re-encode.
	if !needsScale && len(raw) <= maxBytes {
		return "", false
	}
	targetWidth, targetHeight := width, height
	if needsScale {
		if width >= height {
			targetHeight = max(1, height*maxDimension/width)
			targetWidth = maxDimension
		} else {
			targetWidth = max(1, width*maxDimension/height)
			targetHeight = maxDimension
		}
	}
	resized := nearestNeighbor(decoded, targetWidth, targetHeight)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, resized, &jpeg.Options{Quality: quality}); err != nil {
		return "", false
	}
	// Never hand the endpoint a larger payload than the one it already refused.
	if buf.Len() >= len(raw) {
		return "", false
	}
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), true
}

// [nearestNeighbor] Tác dụng: Xử lý nghiệp vụ nearest neighbor | Gọi tới: image.NewRGBA, image.Rect, src.Bounds, bounds.Dy, bounds.Dx, dst.Set.
func nearestNeighbor(src image.Image, width, height int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, width, height))
	bounds := src.Bounds()
	for y := 0; y < height; y++ {
		sy := bounds.Min.Y + y*bounds.Dy()/height
		for x := 0; x < width; x++ {
			sx := bounds.Min.X + x*bounds.Dx()/width
			dst.Set(x, y, src.At(sx, sy))
		}
	}
	return dst
}

// [Blocks] Tác dụng: Xử lý nghiệp vụ blocks | Tệp: internal/agent/media/images.go.
func Blocks(content any) ([]map[string]any, bool) {
	switch blocks := content.(type) {
	case []map[string]any:
		return blocks, true
	case []any:
		out := make([]map[string]any, 0, len(blocks))
		for _, raw := range blocks {
			block, ok := raw.(map[string]any)
			if !ok {
				return nil, false
			}
			out = append(out, block)
		}
		return out, true
	default:
		return nil, false
	}
}

// [ImageSource] Tác dụng: Xử lý nghiệp vụ hình ảnh source | Tệp: internal/agent/media/images.go.
func ImageSource(block map[string]any) string {
	switch image := block["image_url"].(type) {
	case map[string]any:
		if url, ok := image["url"].(string); ok {
			return strings.TrimSpace(url)
		}
	case string:
		return strings.TrimSpace(image)
	}
	return ""
}
