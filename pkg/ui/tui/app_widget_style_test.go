package tui

import (
	"testing"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/fluffyui/backend"
	"m31labs.dev/fluffyui/backend/sim"
	"m31labs.dev/fluffyui/compositor"
)

func TestThemeToBackendStyle_ConvertsColorsAndAttributes(t *testing.T) {
	style := themeToBackendStyle(compositor.DefaultStyle().
		WithFG(compositor.RGB(10, 20, 30)).
		WithBG(compositor.Color256(42)).
		WithBold(true).
		WithItalic(true).
		WithUnderline(true).
		WithDim(true))

	fg, bg, attrs := style.Decompose()
	if fg != backend.ColorRGB(10, 20, 30) {
		t.Fatalf("foreground = %v, want RGB(10,20,30)", fg)
	}
	if bg != backend.Color(42) {
		t.Fatalf("background = %v, want palette 42", bg)
	}
	for _, attr := range []backend.AttrMask{
		backend.AttrBold,
		backend.AttrItalic,
		backend.AttrUnderline,
		backend.AttrDim,
	} {
		if attrs&attr == 0 {
			t.Fatalf("attributes %b missing %b", attrs, attr)
		}
	}
}

func TestCompositorColorToBackend_DefaultAndNone(t *testing.T) {
	for _, color := range []compositor.Color{compositor.ColorDefault, compositor.ColorNone} {
		if got := compositorColorToBackend(color); got != backend.ColorDefault {
			t.Fatalf("compositorColorToBackend(%+v) = %v, want default", color, got)
		}
	}
}

func TestBlendColor_RGBAndPaletteFallback(t *testing.T) {
	black := backend.ColorRGB(0, 0, 0)
	white := backend.ColorRGB(100, 150, 200)

	mid := blendColor(black, white, 0.5)
	r, g, b := mid.RGB()
	if r != 50 || g != 75 || b != 100 {
		t.Fatalf("mid blend RGB = (%d,%d,%d), want (50,75,100)", r, g, b)
	}
	if got := blendColor(backend.ColorRed, backend.ColorBlue, 0.49); got != backend.ColorRed {
		t.Fatalf("palette low blend = %v, want red", got)
	}
	if got := blendColor(backend.ColorRed, backend.ColorBlue, 0.5); got != backend.ColorBlue {
		t.Fatalf("palette high blend = %v, want blue", got)
	}
}

func TestWidgetAppUIConfig_NoColorHighContrastAndSidebarWidth(t *testing.T) {
	t.Run("NO_COLOR env forces monochrome theme", func(t *testing.T) {
		t.Setenv("NO_COLOR", "1")
		app, err := NewWidgetApp(WidgetAppConfig{Backend: sim.New(120, 24)})
		if err != nil {
			t.Fatalf("NewWidgetApp: %v", err)
		}
		if !app.noColor {
			t.Fatal("expected noColor to be enabled when NO_COLOR is set")
		}
		fg, bg, _ := themeToBackendStyle(app.theme.Accent).Decompose()
		if fg != backend.ColorDefault || bg != backend.ColorDefault {
			t.Fatalf("monochrome Accent colors = (%v, %v), want default/default", fg, bg)
		}
		_, _, attrs := app.cursorStyle.Decompose()
		if attrs&backend.AttrReverse == 0 {
			t.Fatalf("monochrome cursor style missing reverse attribute: %v", attrs)
		}
	})

	t.Run("Config.UI wires high_contrast, reduce_animation, and sidebar_width", func(t *testing.T) {
		t.Setenv("NO_COLOR", "")
		uiCfg := &config.UIConfig{
			HighContrast:    true,
			ReduceAnimation: true,
			SidebarWidth:    34,
		}
		app, err := NewWidgetApp(WidgetAppConfig{
			Backend: sim.New(120, 24),
			UI:      uiCfg,
		})
		if err != nil {
			t.Fatalf("NewWidgetApp: %v", err)
		}
		if !app.highContrast {
			t.Fatal("expected highContrast to be true")
		}
		if !app.reduceAnimation {
			t.Fatal("expected reduceAnimation to be true")
		}
		if app.sidebarWidth != 34 {
			t.Fatalf("sidebarWidth = %d, want 34", app.sidebarWidth)
		}
		fg, _, _ := themeToBackendStyle(app.theme.TextPrimary).Decompose()
		if fg != backend.ColorRGB(255, 255, 255) {
			t.Fatalf("high-contrast TextPrimary fg = %v, want RGB(255,255,255)", fg)
		}

		// Runtime ApplyUIConfig updates sidebar width (clamped) and disables high contrast.
		app.ApplyUIConfig(config.UIConfig{
			HighContrast:    false,
			ReduceAnimation: false,
			SidebarWidth:    10, // below minSidebarWidth (18)
		})
		if app.highContrast || app.reduceAnimation {
			t.Fatal("ApplyUIConfig did not update flags")
		}
		if app.sidebarWidth != minSidebarWidth {
			t.Fatalf("clamped sidebarWidth = %d, want %d", app.sidebarWidth, minSidebarWidth)
		}
	})
}
