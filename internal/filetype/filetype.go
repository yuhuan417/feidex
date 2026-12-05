// Package filetype classifies local files by content for backend adapters
// that forward attachment bytes instead of file paths.
package filetype

import "net/http"

// supportedImageMediaTypes lists the raster formats backend attachment
// pipelines can decode. SVG and other vector or exotic formats are excluded on
// purpose: forwarding them as image data fails the whole turn.
var supportedImageMediaTypes = map[string]struct{}{
	"image/png":  {},
	"image/jpeg": {},
	"image/gif":  {},
	"image/webp": {},
}

// ImageMediaType returns the raster image media type of data, or ok=false when
// the bytes are not a supported image. The decision is content-based: a
// renamed archive must never be forwarded as an image, and an image without a
// useful extension must still work.
func ImageMediaType(data []byte) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	detected := http.DetectContentType(data)
	if _, ok := supportedImageMediaTypes[detected]; !ok {
		return "", false
	}
	return detected, true
}
