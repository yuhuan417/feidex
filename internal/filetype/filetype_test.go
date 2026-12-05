package filetype

import "testing"

func TestImageMediaTypeAcceptsRasterFormats(t *testing.T) {
	cases := map[string][]byte{
		"image/png":  {0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0, 0},
		"image/jpeg": {0xff, 0xd8, 0xff, 0xe0, 0, 0},
		"image/gif":  []byte("GIF89a...."),
		"image/webp": append([]byte("RIFF\x00\x00\x00\x00WEBPVP8 "), 0),
	}
	for want, data := range cases {
		got, ok := ImageMediaType(data)
		if !ok || got != want {
			t.Errorf("ImageMediaType(%s bytes) = %q, %v; want %q, true", want, got, ok, want)
		}
	}
}

func TestImageMediaTypeRejectsNonImages(t *testing.T) {
	gzipHeader := []byte{0x1f, 0x8b, 0x08, 0x00, 0x00, 0x00, 0x00, 0x00}
	cases := map[string][]byte{
		"empty":      nil,
		"gzip":       gzipHeader,
		"plain text": []byte("2026-12-05 log line\n"),
		"pdf":        []byte("%PDF-1.7\n"),
		"svg":        []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`),
	}
	for name, data := range cases {
		if mediaType, ok := ImageMediaType(data); ok {
			t.Errorf("%s bytes classified as %q", name, mediaType)
		}
	}
}
