package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()

	origStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe failed: %v", err)
	}
	os.Stdout = w
	defer func() {
		os.Stdout = origStdout
	}()

	fn()

	if err := w.Close(); err != nil {
		t.Fatalf("closing stdout writer failed: %v", err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("reading captured stdout failed: %v", err)
	}
	_ = r.Close()
	return string(out)
}

func TestSendErrorPlain(t *testing.T) {
	output := captureStdout(t, func() {
		sendError(errors.New("plain failure"))
	})

	var msg map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(output)), &msg); err != nil {
		t.Fatalf("failed to unmarshal stdout JSON %q: %v", output, err)
	}
	if msg["type"] != "error" {
		t.Fatalf("expected type=error, got %v", msg["type"])
	}
	if msg["error"] != "plain failure" {
		t.Fatalf("expected error='plain failure', got %v", msg["error"])
	}
	if _, exists := msg["binlogPosition"]; exists {
		t.Fatalf("expected binlogPosition to be omitted, got %v", msg["binlogPosition"])
	}
}

func TestSendErrorWithBinlogPosition(t *testing.T) {
	pos := MysqlBinlogPosition{Name: "mysql-bin.000009", Position: 4096}
	output := captureStdout(t, func() {
		sendError(NewErrorWithBinlogPosition("row error", pos))
	})

	var msg ErrorMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(output)), &msg); err != nil {
		t.Fatalf("failed to unmarshal stdout JSON %q: %v", output, err)
	}
	if msg.Type != "error" || msg.Error != "row error" {
		t.Fatalf("unexpected ErrorMessage: %+v", msg)
	}
	if msg.BinlogPosition == nil || *msg.BinlogPosition != pos {
		t.Fatalf("expected BinlogPosition %+v, got %+v", pos, msg.BinlogPosition)
	}
}

func TestSendMsgBinlogChangeSerialization(t *testing.T) {
	output := captureStdout(t, func() {
		sendMsg(BinlogChangeMessage{
			Type: "binlog_change",
			Event: MysqlBinlogChangeEvent{
				BinlogPosition: MysqlBinlogPosition{Name: "mysql-bin.000001", Position: 512},
				Table:          MysqlBinlogTable{Schema: "app", Name: "users"},
				Insert:         map[string]any{"id": 1, "name": "alice"},
			},
		})
	})

	var decoded map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(output)), &decoded); err != nil {
		t.Fatalf("failed to unmarshal stdout JSON %q: %v", output, err)
	}
	if decoded["type"] != "binlog_change" {
		t.Fatalf("expected type=binlog_change, got %v", decoded["type"])
	}
	event := decoded["event"].(map[string]any)
	if _, hasUpdate := event["update"]; hasUpdate {
		t.Fatalf("expected update to be omitted on insert event")
	}
	if _, hasDelete := event["delete"]; hasDelete {
		t.Fatalf("expected delete to be omitted on insert event")
	}
}

func TestParseMessagesConnectAndErrors(t *testing.T) {
	input := strings.Join([]string{
		`not-valid-json`,
		`{"type":"unknown_cmd"}`,
		`{"type":"connect","config":{"hostname":"127.0.0.1","port":3306,"username":"root","password":"pw","tableRegexes":["app\\.users"],"binlogPosition":{"name":"mysql-bin.000002","position":777},"tls":{"ca":"ca-pem","serverName":"db.example.com"}}}`,
		``,
	}, "\n")

	origStdin := os.Stdin
	rIn, wIn, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe failed: %v", err)
	}
	os.Stdin = rIn
	defer func() {
		os.Stdin = origStdin
	}()

	if _, err := wIn.WriteString(input); err != nil {
		t.Fatalf("writing stdin failed: %v", err)
	}
	_ = wIn.Close()

	ch := make(chan any, 5)
	stdout := captureStdout(t, func() {
		parseMessages(ch)
	})
	_ = rIn.Close()
	close(ch)

	var msgs []any
	for m := range ch {
		msgs = append(msgs, m)
	}
	if len(msgs) != 1 {
		t.Fatalf("expected 1 ConnectMessage, got %d (%+v)", len(msgs), msgs)
	}
	connectMsg, ok := msgs[0].(ConnectMessage)
	if !ok {
		t.Fatalf("expected ConnectMessage, got %T", msgs[0])
	}
	if connectMsg.Config.Hostname != "127.0.0.1" || connectMsg.Config.Port != 3306 {
		t.Fatalf("unexpected connect config: %+v", connectMsg.Config)
	}
	if connectMsg.Config.BinlogPosition == nil || connectMsg.Config.BinlogPosition.Name != "mysql-bin.000002" || connectMsg.Config.BinlogPosition.Pos != 777 {
		t.Fatalf("unexpected binlogPosition: %+v", connectMsg.Config.BinlogPosition)
	}
	if connectMsg.Config.TLS == nil || *connectMsg.Config.TLS != (MysqlBinlogTLSConfig{CA: "ca-pem", ServerName: "db.example.com"}) {
		t.Fatalf("unexpected tls: %+v", connectMsg.Config.TLS)
	}

	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 error JSON lines on stdout, got %d: %q", len(lines), stdout)
	}
	var errMsg2 ErrorMessage
	if err := json.Unmarshal([]byte(lines[1]), &errMsg2); err != nil {
		t.Fatalf("failed to unmarshal second error line: %v", err)
	}
	if errMsg2.Error != "unknown message type" {
		t.Fatalf("expected 'unknown message type', got %q", errMsg2.Error)
	}
}
