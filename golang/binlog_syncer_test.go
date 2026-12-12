package main

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/go-mysql-org/go-mysql/canal"
	"github.com/go-mysql-org/go-mysql/replication"
	"github.com/go-mysql-org/go-mysql/schema"
)

// Compile-time check that canalEventHandler satisfies canal.EventHandler.
var _ canal.EventHandler = (*canalEventHandler)(nil)

func TestCanalEventHandlerString(t *testing.T) {
	eh := &canalEventHandler{}
	if got := eh.String(); got != "canalEventHandler" {
		t.Fatalf("expected String() = %q, got %q", "canalEventHandler", got)
	}
}

func TestCanalEventHandlerEmbeddedDummyMethods(t *testing.T) {
	eh := &canalEventHandler{}

	if err := eh.OnRotate(nil, nil); err != nil {
		t.Fatalf("OnRotate returned unexpected error: %v", err)
	}
	if err := eh.OnTableChanged(nil, "db", "tbl"); err != nil {
		t.Fatalf("OnTableChanged returned unexpected error: %v", err)
	}
	if err := eh.OnRowsQueryEvent(nil); err != nil {
		t.Fatalf("OnRowsQueryEvent returned unexpected error: %v", err)
	}
	if err := eh.OnTableNotFound(&replication.EventHeader{}, &replication.RowsEvent{}); err != schema.ErrTableNotExist {
		t.Fatalf("expected OnTableNotFound to return schema.ErrTableNotExist, got %v", err)
	}
}

func TestErrorWithBinlogPosition(t *testing.T) {
	pos := MysqlBinlogPosition{Name: "mysql-bin.000003", Position: 12345}
	err := NewErrorWithBinlogPosition("enum parse failed", pos)

	if err.Error() != "enum parse failed" {
		t.Fatalf("expected Error() = %q, got %q", "enum parse failed", err.Error())
	}
	if err.BinlogPosition != pos {
		t.Fatalf("expected BinlogPosition = %+v, got %+v", pos, err.BinlogPosition)
	}
}

func TestChannelLoggerWritesToChannel(t *testing.T) {
	ch := make(chan string, 10)
	logger := newChannelLogger(ch, &slog.HandlerOptions{Level: slog.LevelInfo})

	logger.Debug("ignored debug message")
	logger.Info("binlog synced", "file", "mysql-bin.000001")

	select {
	case msg := <-ch:
		if !strings.Contains(msg, "binlog synced") || !strings.Contains(msg, "mysql-bin.000001") {
			t.Fatalf("unexpected log message: %q", msg)
		}
	default:
		t.Fatal("expected info log message on channel, got none")
	}

	select {
	case extra := <-ch:
		t.Fatalf("expected debug message to be filtered out, got extra message: %q", extra)
	default:
	}
}

func TestNewSyncerRejectsUnreachableHost(t *testing.T) {
	_, err := NewSyncer(MysqlBinlogConfig{
		Hostname:     "127.0.0.1",
		Port:         1,
		Username:     "root",
		Password:     "invalid",
		TableRegexes: []string{".*"},
	})
	if err == nil {
		t.Fatal("expected NewSyncer to fail for unreachable host, got nil error")
	}
}
