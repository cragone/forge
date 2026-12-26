package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestBannerIsPlainASCII(t *testing.T) {
	var buf bytes.Buffer
	printBanner(&buf)
	out := buf.String()
	for _, b := range []byte(out) {
		if b >= 0x80 || (b < 0x20 && b != '\n') {
			t.Fatalf("banner has non-plain byte %#x", b)
		}
	}
	if !strings.Contains(out, "F O R G E") {
		t.Errorf("banner lacks the wordmark")
	}
	for _, line := range strings.Split(out, "\n") {
		if len(line) > 80 {
			t.Errorf("banner line wider than 80 columns: %q", line)
		}
	}
}
