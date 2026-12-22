package main

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/scoutme/milk/internal/theme"
)

// The theme carousel's pure render pieces: the name strip (wrapping window,
// candidate bracketed), the swatch row (absent tokens skipped, hex picked by
// terminal ground), the tagline fallback, and the flyover box/overlay
// assembly on top of the shared carouselTestModel.

func TestCarouselStripWindowsAndBracketing(t *testing.T) {
	if got := carouselStrip(nil, 0, 5); got != "" {
		t.Errorf("empty registry strip = %q, want empty", got)
	}

	names := []string{"alpha", "beta", "gamma", "delta", "epsilon"}

	plain := ansi.Strip(carouselStrip(names, 2, 3))
	if !strings.HasPrefix(plain, "‹ ") || !strings.HasSuffix(plain, " ›") {
		t.Errorf("strip missing bookends: %q", plain)
	}
	if !strings.Contains(plain, "[gamma]") {
		t.Errorf("candidate not bracketed: %q", plain)
	}
	if strings.Contains(plain, "alpha") {
		t.Errorf("window must exclude names outside it: %q", plain)
	}

	// A window larger than the registry clamps to len(names).
	plain = ansi.Strip(carouselStrip(names, 0, 99))
	if !strings.Contains(plain, "[alpha]") || !strings.Contains(plain, "epsilon") {
		t.Errorf("clamped window lost entries: %q", plain)
	}

	// Windows wrap around both ends of the registry.
	plain = ansi.Strip(carouselStrip(names, 0, 3))
	if !strings.Contains(plain, "[alpha]") || !strings.Contains(plain, "epsilon") {
		t.Errorf("wrap-around window wrong: %q", plain)
	}
	plain = ansi.Strip(carouselStrip(names, 4, 3))
	if !strings.Contains(plain, "[epsilon]") || !strings.Contains(plain, "alpha") {
		t.Errorf("wrap-around window wrong at the tail: %q", plain)
	}
}

func TestCarouselSwatchesPickHexByGround(t *testing.T) {
	oldDark := darkBackground
	t.Cleanup(func() { darkBackground = oldDark })

	p := theme.Palette{
		Base:   theme.Color{Dark: "#101010", Light: "#f0f0f0"},
		Raised: theme.Color{Dark: "#202020"}, // no Light → falls back to Dark
		Text:   theme.Color{},                // Absent → skipped entirely
		Accent: theme.Color{Dark: "#ff00aa", Light: "#cc0088"},
	}

	darkBackground = true
	plain := ansi.Strip(carouselSwatches(60, p))
	for _, hex := range []string{"#101010", "#202020", "#ff00aa"} {
		if !strings.Contains(plain, hex) {
			t.Errorf("dark ground missing %s: %q", hex, plain)
		}
	}
	if strings.Contains(plain, "#f0f0f0") || strings.Contains(plain, "#cc0088") {
		t.Errorf("dark ground must prefer Dark hexes: %q", plain)
	}

	darkBackground = false
	plain = ansi.Strip(carouselSwatches(60, p))
	for _, hex := range []string{"#f0f0f0", "#202020", "#cc0088"} {
		if !strings.Contains(plain, hex) {
			t.Errorf("light ground missing %s: %q", hex, plain)
		}
	}
}

func TestTaglineOr(t *testing.T) {
	if got := taglineOr("custom line"); got != "custom line" {
		t.Errorf("taglineOr(custom) = %q", got)
	}
	if got := taglineOr(""); got != defaultTagline {
		t.Errorf("taglineOr(empty) = %q, want default %q", got, defaultTagline)
	}
}

func TestRenderThemeCarouselBox(t *testing.T) {
	m := carouselTestModel(t)
	armed := m.pendingThemeCarousel
	candidate := armed.candidate()

	// No pending carousel → nothing to render.
	m.pendingThemeCarousel = nil
	if got := m.renderThemeCarousel(60); got != "" {
		t.Errorf("nil state rendered a box: %q", got)
	}
	m.pendingThemeCarousel = armed

	box := m.renderThemeCarousel(60)
	if box == "" {
		t.Fatal("armed carousel must render a box")
	}
	plain := ansi.Strip(box)
	if !strings.Contains(plain, "theme") {
		t.Errorf("box missing title: %q", plain)
	}
	if !strings.Contains(plain, candidate) {
		t.Errorf("box missing candidate %q: %q", candidate, plain)
	}
	if !strings.Contains(plain, "enter apply") {
		t.Errorf("box missing key footer: %q", plain)
	}

	// An unknown candidate has no registry entry → no box.
	m.pendingThemeCarousel = &themeCarouselState{
		names: []string{"no-such-theme-xyz"},
		orig:  armed.orig,
	}
	if got := m.renderThemeCarousel(60); got != "" {
		t.Errorf("unknown candidate rendered %q, want empty", got)
	}
}

func TestOverlayThemeCarousel(t *testing.T) {
	m := carouselTestModel(t)

	out := m.overlayThemeCarousel("BASELINE")
	plain := ansi.Strip(out)
	if !strings.Contains(plain, "BASELINE") {
		t.Errorf("overlay dropped the transcript block: %q", plain)
	}
	if !strings.Contains(plain, "theme") {
		t.Errorf("overlay missing the flyover box: %q", plain)
	}

	// nil state passes the block through untouched.
	armed := m.pendingThemeCarousel
	m.pendingThemeCarousel = nil
	if got := m.overlayThemeCarousel("BASELINE"); got != "BASELINE" {
		t.Errorf("nil state overlay = %q, want BASELINE unchanged", got)
	}
	m.pendingThemeCarousel = armed
}
