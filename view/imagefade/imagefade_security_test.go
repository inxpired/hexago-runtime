package imagefade_test

// imagefade_security_test.go — sec3-C regression guard for the safeURL
// chokepoint in imgTag / pictureTag (issues #824/#940 class).
//
// Before the fix, imgTag and pictureTag wrote the src / srcset URL through
// htmlAttrEscape only — no scheme guard — so a caller-supplied
// javascript:/data:/vbscript: src would reach the browser's image-fetch
// pipeline. This file enumerates the dangerous cases and the legitimate
// pass-through cases for both code paths (img and picture).

import (
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/view/imagefade"
)

var dangerousURLPayloads = []string{
	"javascript:alert(1)",
	"JaVaScRiPt:alert(1)",
	"data:text/html,<script>alert(1)</script>",
	"vbscript:msgbox(1)",
}

// TestImageFade_ImgSrcDangerousSchemeNeutralised asserts that a dangerous URL
// passed as the src argument to ImageFade does not appear in the rendered HTML
// output. Both the img path (Picture: false) and the picture path
// (Picture: true) must neutralise the scheme.
func TestImageFade_ImgSrcDangerousSchemeNeutralised(t *testing.T) {
	for _, payload := range dangerousURLPayloads {
		for _, usePicture := range []bool{false, true} {
			name := payload
			if usePicture {
				name += "/picture"
			} else {
				name += "/img"
			}
			t.Run(name, func(t *testing.T) {
				got := renderHTML(t, imagefade.ImageFade(payload, "alt", imagefade.ImageFadeOpts{
					Picture: usePicture,
				}))
				lower := strings.ToLower(got)
				for _, scheme := range []string{"javascript:", "vbscript:", "data:"} {
					if strings.Contains(lower, scheme) {
						t.Errorf("dangerous scheme %q survived for payload %q (usePicture=%v)\n HTML: %s",
							scheme, payload, usePicture, got)
					}
				}
			})
		}
	}
}

// TestImageFade_ImgSrcLegitimatePassThrough guards against over-blocking: a
// real /absolute or https:// URL must pass through the safeURL filter
// unchanged in both render paths.
func TestImageFade_ImgSrcLegitimatePassThrough(t *testing.T) {
	for _, src := range []string{"/img/hero.webp", "https://cdn.example.com/photo.jpg", "./hero.png"} {
		for _, usePicture := range []bool{false, true} {
			name := src
			if usePicture {
				name += "/picture"
			} else {
				name += "/img"
			}
			t.Run(name, func(t *testing.T) {
				got := renderHTML(t, imagefade.ImageFade(src, "alt", imagefade.ImageFadeOpts{
					Picture: usePicture,
				}))
				if !strings.Contains(got, src) {
					t.Errorf("legitimate src %q was blocked (usePicture=%v)\n HTML: %s",
						src, usePicture, got)
				}
			})
		}
	}
}
