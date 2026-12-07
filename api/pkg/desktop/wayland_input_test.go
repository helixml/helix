//go:build linux

package desktop

import "testing"

func TestWaylandInputRejectsUnavailablePointer(t *testing.T) {
	input := &WaylandInput{}

	if err := input.MouseMoveAbsolute(0.5, 0.5, 1920, 1080); err == nil {
		t.Fatal("expected unavailable pointer error for absolute movement")
	}
	if err := input.MouseButtonDown(1); err == nil {
		t.Fatal("expected unavailable pointer error for button down")
	}
	if err := input.MouseButtonUp(1); err == nil {
		t.Fatal("expected unavailable pointer error for button up")
	}
}

func TestWaylandInputRejectsUnsupportedButton(t *testing.T) {
	input := &WaylandInput{}

	if err := input.MouseButtonDown(0); err == nil {
		t.Fatal("expected unsupported button error")
	}
	if err := input.MouseButtonUp(4); err == nil {
		t.Fatal("expected unsupported button error")
	}
}
