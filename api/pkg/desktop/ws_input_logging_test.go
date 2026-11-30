package desktop

import (
	"bytes"
	"encoding/binary"
	"log/slog"
	"strings"
	"testing"
)

func TestWebSocketMouseUnavailableLogsDebug(t *testing.T) {
	var logs bytes.Buffer
	server := &Server{
		logger:       slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		screenWidth:  1920,
		screenHeight: 1080,
	}

	server.handleMouseButtonClick(1, true)
	data := make([]byte, 9)
	binary.BigEndian.PutUint16(data[5:7], 1920)
	binary.BigEndian.PutUint16(data[7:9], 1080)
	server.handleWSMouseAbsoluteWithClient(data, "", 0)

	output := logs.String()
	if !strings.Contains(output, "level=DEBUG") || strings.Contains(output, "level=ERROR") {
		t.Fatalf("expected only debug logs for unavailable input, got %q", output)
	}
}

func TestWebSocketMouseUnexpectedFailureLogsError(t *testing.T) {
	var logs bytes.Buffer
	server := &Server{
		logger:       slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		waylandInput: &WaylandInput{},
	}

	server.handleMouseButtonClick(0, true)

	if output := logs.String(); !strings.Contains(output, "level=ERROR") {
		t.Fatalf("expected error log for unexpected input failure, got %q", output)
	}
}
