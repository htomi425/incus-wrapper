package guard

import (
	"strings"
	"testing"
)

func TestImageSource(t *testing.T) {
	in := createRequest{Name: "app", Type: "container", Source: imageSource{Type: "image", Fingerprint: strings.Repeat("a", 64)}}
	req, ok := in.build()
	if !ok || req.Source.Fingerprint != in.Source.Fingerprint || len(req.Devices) != 0 {
		t.Fatal("local image")
	}
	in.Source.Alias = "other"
	if _, ok := in.build(); ok {
		t.Fatal("ambiguous image")
	}
	for _, server := range []string{"https://", "https://example.org:65536", "http://example.org", "https://user@example.org", "https://example.org?q=x"} {
		s := imageSource{Type: "image", Server: server, Mode: "pull", Protocol: "incus", Alias: "test"}
		if s.valid() {
			t.Fatal("invalid remote")
		}
	}
}
