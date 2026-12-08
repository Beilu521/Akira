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
	if !strings.HasPrefix(out[0], "\x1b[38;2;0;229;255m") {
		t.Fatalf("first line should start with cyan truecolor, got %q", out[0][:min(30, len(out[0]))])
	}
	last := out[len(bannerLines)-1]
	if !strings.HasPrefix(last, "\x1b[38;2;124;77;255m") {
		t.Fatalf("last line should start with violet truecolor, got %q", last[:min(30, len(last))])
	}
}

func TestLerpEndpoints(t *testing.T) {
	if lerp(10, 20, 0) != 10 || lerp(10, 20, 1) != 20 {
		t.Fatal("lerp endpoints broken")
	}
}
