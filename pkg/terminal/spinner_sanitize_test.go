package terminal

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestSpinnerStopMethodsSanitizeMessages(t *testing.T) {
	const unsafe = "safe\x1b[31mCSI\x1b[0m\x1b]0;OSC\x07\x1b[2J"
	for _, tc := range []struct {
		name string
		stop func(*Spinner, string)
	}{
		{"message", (*Spinner).StopWithMessage},
		{"success", (*Spinner).StopWithSuccess},
		{"error", (*Spinner).StopWithError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			s := NewSpinnerWithOutput(&buf, "")
			s.SetNoColor(true)
			tc.stop(s, unsafe)
			got := buf.String()
			if strings.ContainsAny(got, "\x1b\x00") || strings.Contains(got, "OSC") || strings.Contains(got, "2J") || !strings.Contains(got, "safeCSI") {
				t.Fatalf("unsafe spinner output: %q", got)
			}
		})
	}
}

func TestSpinnerAnimatedTickSanitizesText(t *testing.T) {
	var buf bytes.Buffer
	s := NewSpinnerWithOutput(&buf, "msg\x1b[2Junsafe\x1b]0;x\x07")
	s.SetNoColor(true)
	s.SetFrames([]string{"frame\x1b[31munsafe\x1b]0;x\x07"})
	s.WithoutTime()
	s.Start()
	time.Sleep(100 * time.Millisecond)
	s.Stop()
	got := buf.String()
	if strings.Contains(got, "\x1b[2J") || strings.Contains(got, "\x1b]0;") || !strings.Contains(got, "frameunsafe msgunsafe") {
		t.Fatalf("unsafe animated output: %q", got)
	}
}

func TestSpinnerConstructorAndSetMessageSanitize(t *testing.T) {
	var buf bytes.Buffer
	s := NewSpinnerWithOutput(&buf, "initial\x1b[2Junsafe")
	s.SetMessage("updated\x1b]0;x\x07unsafe")
	s.SetNoColor(true)
	s.SetFrames([]string{"frame"})
	s.WithoutTime()
	s.Start()
	time.Sleep(100 * time.Millisecond)
	s.Stop()
	if got := buf.String(); strings.Contains(got, "\x1b") || !strings.Contains(got, "frame updatedunsafe") {
		t.Fatalf("unexpected output: %q", got)
	}
}

func TestSpinnerSetFramesSanitizesEscapeSequences(t *testing.T) {
	var buf bytes.Buffer
	s := NewSpinnerWithOutput(&buf, "message")
	s.SetNoColor(true)
	s.SetFrames([]string{"f\x1b[31mrame"})
	s.WithoutTime()
	s.Start()
	time.Sleep(100 * time.Millisecond)
	s.Stop()
	if got := buf.String(); strings.Contains(got, "\x1b") || !strings.Contains(got, "frame") {
		t.Fatalf("unexpected output: %q", got)
	}
}

// Keep constructor coverage explicit for its message sanitization path.
func TestNewSpinnerSanitizesMessage(t *testing.T) {
	s := NewSpinner("bad\x1b[2Jtext")
	if strings.Contains(s.message, "\x1b") || s.message != "badtext" {
		t.Fatalf("message = %q", s.message)
	}
}
