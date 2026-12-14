package desktop

import (
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestStreamReadLoopDoesNotBlockInputBehindPong(t *testing.T) {
	client, ws := streamTestWebSocketPair(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	streamer := NewVideoStreamer(0, 0, 0, StreamConfig{}, ws, logger)
	streamer.encoderLatencyUs.Store(1234000)
	server := &Server{logger: logger, screenWidth: 1920, screenHeight: 1080}

	originalX, originalY, _ := GetGlobalCursorState().Get()
	defer GetGlobalCursorState().UpdatePosition(originalX, originalY)
	GetGlobalCursorState().UpdatePosition(0, 0)

	streamer.wsMu.Lock()
	locked := true
	defer func() {
		if locked {
			streamer.wsMu.Unlock()
		}
	}()

	readDone := make(chan error, 1)
	go func() {
		readDone <- streamer.readClientMessages(server, newKeyboardClient(), false, func() *ConnectedClient { return nil })
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go streamer.heartbeat(ctx)

	ping := func(sequence uint32, clientTime uint64) []byte {
		message := make([]byte, 13)
		message[0] = StreamMsgPing
		binary.BigEndian.PutUint32(message[1:5], sequence)
		binary.BigEndian.PutUint64(message[5:13], clientTime)
		return message
	}
	for _, message := range [][]byte{ping(41, 123455), ping(42, 123456)} {
		if err := client.WriteMessage(websocket.BinaryMessage, message); err != nil {
			t.Fatal(err)
		}
	}
	mouseMove := []byte{
		StreamMsgMouseAbsolute, 1,
		0x03, 0xc0,
		0x02, 0x1c,
		0x07, 0x80,
		0x04, 0x38,
	}
	if err := client.WriteMessage(websocket.BinaryMessage, mouseMove); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(time.Second)
	for {
		x, y, _ := GetGlobalCursorState().Get()
		if x == 960 && y == 540 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("input dispatch blocked behind a WebSocket write")
		}
		time.Sleep(time.Millisecond)
	}

	streamer.wsMu.Unlock()
	locked = false
	if err := client.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	for {
		messageType, message, err := client.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		if messageType != websocket.BinaryMessage || len(message) == 0 || message[0] != StreamMsgPong {
			continue
		}
		if len(message) != 29 {
			t.Fatalf("pong length = %d, want 29", len(message))
		}
		if got := binary.BigEndian.Uint32(message[1:5]); got != 42 {
			t.Fatalf("pong sequence = %d, want 42", got)
		}
		if got := binary.BigEndian.Uint64(message[5:13]); got != 123456 {
			t.Fatalf("pong client time = %d, want 123456", got)
		}
		if got := binary.BigEndian.Uint16(message[21:23]); got != 1234 {
			t.Fatalf("pong encoder latency = %dms, want 1234ms", got)
		}
		break
	}

	client.Close()
	select {
	case <-readDone:
	case <-time.After(time.Second):
		t.Fatal("stream read loop did not stop after client closed")
	}
}

func TestStreamReadLoopRejectsReadOnlyInput(t *testing.T) {
	client, ws := streamTestWebSocketPair(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	streamer := NewVideoStreamer(0, 0, 0, StreamConfig{}, ws, logger)
	server := &Server{logger: logger, screenWidth: 1920, screenHeight: 1080}

	originalX, originalY, _ := GetGlobalCursorState().Get()
	defer GetGlobalCursorState().UpdatePosition(originalX, originalY)
	GetGlobalCursorState().UpdatePosition(0, 0)

	readDone := make(chan error, 1)
	go func() {
		readDone <- streamer.readClientMessages(server, newKeyboardClient(), true, func() *ConnectedClient { return nil })
	}()
	mouseMove := []byte{
		StreamMsgMouseAbsolute, 1,
		0x03, 0xc0,
		0x02, 0x1c,
		0x07, 0x80,
		0x04, 0x38,
	}
	if err := client.WriteMessage(websocket.BinaryMessage, mouseMove); err != nil {
		t.Fatal(err)
	}
	control := append([]byte{StreamMsgControlMessage}, []byte(`{"set_video_enabled":false}`)...)
	if err := client.WriteMessage(websocket.BinaryMessage, control); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(time.Second)
	for streamer.videoEnabled.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if streamer.videoEnabled.Load() {
		t.Fatal("stream read loop did not process control message")
	}
	x, y, _ := GetGlobalCursorState().Get()
	if x != 0 || y != 0 {
		t.Fatalf("read-only input moved cursor to (%d, %d)", x, y)
	}

	client.Close()
	select {
	case <-readDone:
	case <-time.After(time.Second):
		t.Fatal("stream read loop did not stop after client closed")
	}
}

func streamTestWebSocketPair(t *testing.T) (*websocket.Conn, *websocket.Conn) {
	t.Helper()
	serverConn := make(chan *websocket.Conn, 1)
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		serverConn <- conn
	}))
	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(httpServer.URL, "http"), nil)
	if err != nil {
		httpServer.Close()
		t.Fatal(err)
	}
	ws := <-serverConn
	t.Cleanup(func() {
		client.Close()
		ws.Close()
		httpServer.Close()
	})
	return client, ws
}
