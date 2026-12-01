package tui

import (
	"testing"
	"time"

	"m31labs.dev/fluffyui/backend/sim"
)

func TestWidgetAppUpdateAnimations_ExpiresStatusOverrideAndCtrlC(t *testing.T) {
	be := sim.New(80, 24)
	app, err := NewWidgetApp(WidgetAppConfig{Backend: be})
	if err != nil {
		t.Fatalf("NewWidgetApp: %v", err)
	}

	now := time.Unix(300, 0)
	app.statusOverride = "Copied"
	app.statusOverrideUntil = now.Add(-time.Nanosecond)
	app.statusBar.SetStatus("Copied")
	app.ctrlCArmedUntil = now.Add(-time.Nanosecond)

	if !app.updateAnimations(now) {
		t.Fatal("expired status override should dirty the app")
	}
	if app.statusOverride != "" || !app.statusOverrideUntil.IsZero() {
		t.Fatal("expired status override should be cleared")
	}
	if !app.ctrlCArmedUntil.IsZero() {
		t.Fatal("expired ctrl-c arm should be cleared")
	}
	if got := app.statusBar.Status(); got != "Ready" {
		t.Fatalf("status = %q, want Ready", got)
	}
}

func TestWidgetAppTickCursorPulse_RespectsInterval(t *testing.T) {
	be := sim.New(80, 24)
	app, err := NewWidgetApp(WidgetAppConfig{Backend: be})
	if err != nil {
		t.Fatalf("NewWidgetApp: %v", err)
	}

	now := time.Unix(400, 0)
	app.processActive = true
	app.cursorPulsePeriod = time.Second
	app.cursorPulseInterval = 50 * time.Millisecond
	app.cursorPulseStart = now.Add(-250 * time.Millisecond)
	app.cursorPulseLast = now.Add(-app.cursorPulseInterval)
	app.cursorStyle = app.cursorStyleForPhase(0)
	app.inputArea.SetCursorStyle(app.cursorStyle)

	if !app.tickCursorPulse(now) {
		t.Fatal("cursor pulse should dirty when active and the interval has elapsed")
	}
	if app.cursorPulseLast != now {
		t.Fatalf("cursorPulseLast = %v, want %v", app.cursorPulseLast, now)
	}

	if app.tickCursorPulse(now.Add(10 * time.Millisecond)) {
		t.Fatal("cursor pulse should not dirty before the next interval")
	}
}

func TestWidgetAppTickCursorPulse_IdleAndReduceAnimationStayStatic(t *testing.T) {
	tests := []struct {
		name            string
		reduceAnimation bool
		processActive   bool
	}{
		{name: "idle app uses static cursor", reduceAnimation: false, processActive: false},
		{name: "reduce animation keeps cursor static while active", reduceAnimation: true, processActive: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, err := NewWidgetApp(WidgetAppConfig{
				Backend:         sim.New(80, 24),
				ReduceAnimation: tt.reduceAnimation,
			})
			if err != nil {
				t.Fatalf("NewWidgetApp: %v", err)
			}
			app.processActive = tt.processActive
			now := time.Unix(500, 0)
			if app.tickCursorPulse(now) {
				t.Fatal("static cursor should not dirty when already initialized")
			}
			if app.tickCursorPulse(now.Add(5 * time.Second)) {
				t.Fatal("static cursor should not pulse over time")
			}
		})
	}
}

func TestWidgetAppNextFrameDelay_IdleSleepsWithoutWakeups(t *testing.T) {
	app, err := NewWidgetApp(WidgetAppConfig{Backend: sim.New(80, 24)})
	if err != nil {
		t.Fatalf("NewWidgetApp: %v", err)
	}
	now := time.Unix(600, 0)
	app.dirty = false
	app.lastRender = now

	if delay, ok := app.nextFrameDelay(now); ok {
		t.Fatalf("idle nextFrameDelay = (%v, %v), want (0, false)", delay, ok)
	}

	// Dirty state renders immediately when frame budget has elapsed.
	app.dirty = true
	if delay, ok := app.nextFrameDelay(now.Add(activeFrameInterval)); !ok || delay != 0 {
		t.Fatalf("dirty nextFrameDelay after frame interval = (%v, %v), want (0, true)", delay, ok)
	}

	// Dirty state within frame interval coalesces to remaining frame budget.
	if delay, ok := app.nextFrameDelay(now.Add(4 * time.Millisecond)); !ok || delay != 12*time.Millisecond {
		t.Fatalf("dirty nextFrameDelay within frame interval = (%v, %v), want (12ms, true)", delay, ok)
	}
	app.dirty = false

	// Status override schedules a single expiration wake.
	app.statusOverride = "Copied"
	app.statusOverrideUntil = now.Add(2 * time.Second)
	if delay, ok := app.nextFrameDelay(now); !ok || delay != 2*time.Second {
		t.Fatalf("override nextFrameDelay = (%v, %v), want (2s, true)", delay, ok)
	}
	app.statusOverride = ""
	app.statusOverrideUntil = time.Time{}

	// ReduceAnimation slows active process status ticks to 1s and skips 50ms cursor pulse.
	app.reduceAnimation = true
	app.processActive = true
	app.processLastTick = now
	if delay, ok := app.nextFrameDelay(now); !ok || delay != time.Second {
		t.Fatalf("reduceAnimation active nextFrameDelay = (%v, %v), want (1s, true)", delay, ok)
	}
	if status := app.formatProcessStatus(now); status[0] != '*' {
		t.Fatalf("reduceAnimation process status = %q, want static '*' prefix", status)
	}
}

func TestWidgetAppCommandPalette_IncludesNewCommandsAndShortcuts(t *testing.T) {
	var submitted []string
	var variantCycles, recentCycles int
	app, err := NewWidgetApp(WidgetAppConfig{
		Backend: sim.New(120, 30),
		OnSubmit: func(text string) {
			submitted = append(submitted, text)
		},
	})
	if err != nil {
		t.Fatalf("NewWidgetApp: %v", err)
	}
	app.SetModelVariantCallbacks(
		func() { variantCycles++ },
		func() { recentCycles++ },
	)

	app.handlePaletteCommand("undo")
	app.handlePaletteCommand("redo")
	app.handlePaletteCommand("sessions")
	app.handlePaletteCommand("cycle-variant")
	app.handlePaletteCommand("cycle-recent-model")

	if len(submitted) != 3 || submitted[0] != "/undo" || submitted[1] != "/redo" || submitted[2] != "/sessions" {
		t.Fatalf("submitted commands = %v, want [/undo /redo /sessions]", submitted)
	}
	if variantCycles != 1 || recentCycles != 1 {
		t.Fatalf("cycles = variant:%d recent:%d, want 1/1", variantCycles, recentCycles)
	}

	app.handlePaletteCommand("resume")
	if got := app.inputArea.Text(); got != "/resume " {
		t.Fatalf("resume prefill = %q, want '/resume '", got)
	}
	app.handlePaletteCommand("skill")
	if got := app.inputArea.Text(); got != "/skill " {
		t.Fatalf("skill prefill = %q, want '/skill '", got)
	}

	beforeLayers := app.screen.LayerCount()
	app.handlePaletteCommand("search")
	if got := app.screen.LayerCount(); got != beforeLayers+1 {
		t.Fatalf("search overlay layer count = %d, want %d", got, beforeLayers+1)
	}
}
