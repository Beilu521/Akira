package main

import (
	"strings"
	"testing"
)

func TestRenderBannerPlain(t *testing.T) {
	for _, line := range renderBanner(false) {
		if strings.ContainsRune(line, '\x1b') {
			t.Fatalf("plain banner must not contain ANSI escapes: %q", line)
		}
	}
}

func TestRenderBannerColored(t *testing.T) {
	out := renderBanner(true)
	if !strings.HasPrefix(out[0], "\x1b[38;2;255;197;61m") {
		t.Fatalf("first line should start with golden truecolor, got %q", out[0][:min(30, len(out[0]))])
	}
	last := out[len(bannerLines)-1]
	if !strings.HasPrefix(last, "\x1b[38;2;255;78;17m") {
		t.Fatalf("last line should start with deep-orange truecolor, got %q", last[:min(30, len(last))])
	}
}

func TestLerpEndpoints(t *testing.T) {
	if lerp(10, 20, 0) != 10 || lerp(10, 20, 1) != 20 {
		t.Fatal("lerp endpoints broken")
	}
}
