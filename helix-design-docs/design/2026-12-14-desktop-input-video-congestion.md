# Desktop input blocked by video backpressure

Date: 2026-12-14.

## Problem

The Meta desktop viewer showed long pauses and did not accept mouse or keyboard
input. Screenshot mode reported 2,565 ms RTT and 0.8 FPS. Video mode later
reported 3,731 ms RTT and +11,036 ms frame drift. At the 5 Mbps minimum, RTT
was 366 ms and frame drift was +96 ms, but input still did not respond.

The live bridge reported `read_only=false`, so the viewer was permitted to send
input.

## Cause

The browser sends an application ping every 500 ms. The bridge handled that
ping in its WebSocket read loop and synchronously tried to write the pong
through the same write mutex used by video frames. Live bridge metrics recorded
video WebSocket writes blocking for up to 19.646 seconds. While the write was
blocked, the read loop could not reach subsequent mouse or keyboard messages.

The read loop and write-lock ownership live in
[`api/pkg/desktop/ws_stream.go`](../../api/pkg/desktop/ws_stream.go).

## Fix

Application pongs now use a bounded, single-slot, latest-wins queue drained by
the existing heartbeat writer. The input read loop no longer waits for the
video WebSocket write mutex. All writes remain serialized, and read-only
viewers still reject input.

The socket-level regression coverage is in
[`api/pkg/desktop/ws_stream_input_test.go`](../../api/pkg/desktop/ws_stream_input_test.go).

## Verification

The tests exercise the actual socket read loop with a ping followed by mouse
input while the video write mutex is held, and verify that read-only input is
rejected. The CGO-disabled desktop package tests, targeted race tests and
repeated focused runs passed.

The tests use desktop package stubs and a local WebSocket; they do not verify
GNOME Mutter input injection on Meta.
