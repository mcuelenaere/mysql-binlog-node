package main

import (
	"fmt"
	"math"
	"reflect"
	"testing"

	"github.com/go-mysql-org/go-mysql/canal"
	"github.com/go-mysql-org/go-mysql/mysql"
	"github.com/go-mysql-org/go-mysql/schema"
)

func newTestRowsEventHandler(pos mysql.Position) (*canalEventHandler, chan MysqlBinlogChangeEvent, chan error) {
	events := make(chan MysqlBinlogChangeEvent, 16)
	errorsCh := make(chan error, 16)
	eh := &canalEventHandler{
		syncedPosition: func() mysql.Position {
			return pos
		},
		events: events,
		errors: errorsCh,
	}
	return eh, events, errorsCh
}

func TestOnRowEnumValues(t *testing.T) {
	pos := mysql.Position{Name: "mysql-bin.000001", Pos: 1234}
	expectedPos := MysqlBinlogPosition{Name: "mysql-bin.000001", Position: 1234}

	table := &schema.Table{
		Schema: "testdb",
		Name:   "items",
		Columns: []schema.TableColumn{
			{Name: "id", Type: schema.TYPE_NUMBER},
			{Name: "size", Type: schema.TYPE_ENUM, EnumValues: []string{"small", "medium", "large"}},
		},
	}

	validCases := []struct {
		name     string
		rawValue any
		expected any
	}{
		{name: "zero enum value maps to empty string", rawValue: int64(0), expected: ""},
		{name: "first enum value", rawValue: int64(1), expected: "small"},
		{name: "middle enum value", rawValue: int64(2), expected: "medium"},
		{name: "last enum value", rawValue: int64(3), expected: "large"},
		{name: "null enum value", rawValue: nil, expected: nil},
	}

	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			eh, events, errorsCh := newTestRowsEventHandler(pos)
			err := eh.OnRow(&canal.RowsEvent{
				Table:  table,
				Action: canal.InsertAction,
				Rows:   [][]any{{int64(1), tc.rawValue}},
			})
			if err != nil {
				t.Fatalf("OnRow returned unexpected error: %v", err)
			}
			if len(errorsCh) != 0 {
				t.Fatalf("expected 0 errors, got %d: %v", len(errorsCh), <-errorsCh)
			}
			if len(events) != 1 {
				t.Fatalf("expected 1 event, got %d", len(events))
			}

			ev := <-events
			if ev.BinlogPosition != expectedPos {
				t.Errorf("BinlogPosition = %+v, want %+v", ev.BinlogPosition, expectedPos)
			}
			if !reflect.DeepEqual(ev.Insert["size"], tc.expected) {
				t.Errorf("Insert[size] = %#v, want %#v", ev.Insert["size"], tc.expected)
			}
		})
	}

	invalidCases := []struct {
		name     string
		rawValue any
	}{
		{name: "negative enum value", rawValue: int64(-1)},
		{name: "very negative enum value", rawValue: int64(math.MinInt64)},
		{name: "out of range high enum value", rawValue: int64(4)},
		{name: "large out of range high enum value", rawValue: int64(1 << 32)},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			eh, events, errorsCh := newTestRowsEventHandler(pos)
			err := eh.OnRow(&canal.RowsEvent{
				Table:  table,
				Action: canal.InsertAction,
				Rows:   [][]any{{int64(1), tc.rawValue}},
			})
			if err != nil {
				t.Fatalf("OnRow returned unexpected error: %v", err)
			}
			if len(events) != 0 {
				t.Fatalf("expected 0 events, got %d", len(events))
			}
			if len(errorsCh) != 1 {
				t.Fatalf("expected 1 error, got %d", len(errorsCh))
			}

			gotErr := <-errorsCh
			errWithPos, ok := gotErr.(ErrorWithBinlogPosition)
			if !ok {
				t.Fatalf("expected ErrorWithBinlogPosition, got %T (%v)", gotErr, gotErr)
			}
			if errWithPos.BinlogPosition != expectedPos {
				t.Errorf("error BinlogPosition = %+v, want %+v", errWithPos.BinlogPosition, expectedPos)
			}
		})
	}
}

func TestOnRowSetValues(t *testing.T) {
	pos := mysql.Position{Name: "mysql-bin.000002", Pos: 5678}
	expectedPos := MysqlBinlogPosition{Name: "mysql-bin.000002", Position: 5678}

	table := &schema.Table{
		Schema: "testdb",
		Name:   "flags",
		Columns: []schema.TableColumn{
			{Name: "id", Type: schema.TYPE_NUMBER},
			{Name: "perms", Type: schema.TYPE_SET, SetValues: []string{"read", "write", "exec"}},
		},
	}

	validCases := []struct {
		name     string
		rawValue any
		expected any
	}{
		{name: "zero set value", rawValue: int64(0), expected: []string{}},
		{name: "single flag", rawValue: int64(0b010), expected: []string{"write"}},
		{name: "multiple flags", rawValue: int64(0b101), expected: []string{"read", "exec"}},
		{name: "all flags", rawValue: int64(0b111), expected: []string{"read", "write", "exec"}},
		{name: "null set value", rawValue: nil, expected: nil},
	}

	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			eh, events, errorsCh := newTestRowsEventHandler(pos)
			err := eh.OnRow(&canal.RowsEvent{
				Table:  table,
				Action: canal.InsertAction,
				Rows:   [][]any{{int64(1), tc.rawValue}},
			})
			if err != nil {
				t.Fatalf("OnRow returned unexpected error: %v", err)
			}
			if len(errorsCh) != 0 {
				t.Fatalf("expected 0 errors, got %d: %v", len(errorsCh), <-errorsCh)
			}
			if len(events) != 1 {
				t.Fatalf("expected 1 event, got %d", len(events))
			}

			ev := <-events
			if !reflect.DeepEqual(ev.Insert["perms"], tc.expected) {
				t.Errorf("Insert[perms] = %#v, want %#v", ev.Insert["perms"], tc.expected)
			}
		})
	}

	invalidCases := []struct {
		name     string
		rawValue any
	}{
		{name: "negative set value", rawValue: int64(-1)},
		{name: "min int64 set value", rawValue: int64(math.MinInt64)},
		{name: "out of range high set value", rawValue: int64(8)},
		{name: "large out of range high set value", rawValue: int64(1 << 20)},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			eh, events, errorsCh := newTestRowsEventHandler(pos)
			err := eh.OnRow(&canal.RowsEvent{
				Table:  table,
				Action: canal.InsertAction,
				Rows:   [][]any{{int64(1), tc.rawValue}},
			})
			if err != nil {
				t.Fatalf("OnRow returned unexpected error: %v", err)
			}
			if len(events) != 0 {
				t.Fatalf("expected 0 events, got %d", len(events))
			}
			if len(errorsCh) != 1 {
				t.Fatalf("expected 1 error, got %d", len(errorsCh))
			}

			gotErr := <-errorsCh
			errWithPos, ok := gotErr.(ErrorWithBinlogPosition)
			if !ok {
				t.Fatalf("expected ErrorWithBinlogPosition, got %T (%v)", gotErr, gotErr)
			}
			if errWithPos.BinlogPosition != expectedPos {
				t.Errorf("error BinlogPosition = %+v, want %+v", errWithPos.BinlogPosition, expectedPos)
			}
		})
	}
}

func TestOnRowSet64Members(t *testing.T) {
	pos := mysql.Position{Name: "mysql-bin.000003", Pos: 99}
	expectedPos := MysqlBinlogPosition{Name: "mysql-bin.000003", Position: 99}

	members := make([]string, 64)
	for i := range members {
		members[i] = fmt.Sprintf("m%d", i)
	}

	table := &schema.Table{
		Schema: "testdb",
		Name:   "bigset",
		Columns: []schema.TableColumn{
			{Name: "flags", Type: schema.TYPE_SET, SetValues: members},
		},
	}

	t.Run("zero value on 64-member set succeeds without shift overflow", func(t *testing.T) {
		eh, events, errorsCh := newTestRowsEventHandler(pos)
		if err := eh.OnRow(&canal.RowsEvent{
			Table:  table,
			Action: canal.InsertAction,
			Rows:   [][]any{{int64(0)}},
		}); err != nil {
			t.Fatalf("OnRow returned unexpected error: %v", err)
		}
		if len(errorsCh) != 0 {
			t.Fatalf("expected 0 errors, got %d: %v", len(errorsCh), <-errorsCh)
		}
		if len(events) != 1 {
			t.Fatalf("expected 1 event, got %d", len(events))
		}
		ev := <-events
		if !reflect.DeepEqual(ev.Insert["flags"], []string{}) {
			t.Errorf("Insert[flags] = %#v, want []string{}", ev.Insert["flags"])
		}
	})

	t.Run("low and high bits on 64-member set", func(t *testing.T) {
		eh, events, errorsCh := newTestRowsEventHandler(pos)
		bitmask := int64(1) | (int64(1) << 62)
		if err := eh.OnRow(&canal.RowsEvent{
			Table:  table,
			Action: canal.InsertAction,
			Rows:   [][]any{{bitmask}},
		}); err != nil {
			t.Fatalf("OnRow returned unexpected error: %v", err)
		}
		if len(errorsCh) != 0 {
			t.Fatalf("expected 0 errors, got %d: %v", len(errorsCh), <-errorsCh)
		}
		if len(events) != 1 {
			t.Fatalf("expected 1 event, got %d", len(events))
		}
		ev := <-events
		want := []string{"m0", "m62"}
		if !reflect.DeepEqual(ev.Insert["flags"], want) {
			t.Errorf("Insert[flags] = %#v, want %#v", ev.Insert["flags"], want)
		}
	})

	t.Run("negative value on 64-member set returns ErrorWithBinlogPosition", func(t *testing.T) {
		eh, events, errorsCh := newTestRowsEventHandler(pos)
		if err := eh.OnRow(&canal.RowsEvent{
			Table:  table,
			Action: canal.InsertAction,
			Rows:   [][]any{{int64(-1)}},
		}); err != nil {
			t.Fatalf("OnRow returned unexpected error: %v", err)
		}
		if len(events) != 0 {
			t.Fatalf("expected 0 events, got %d", len(events))
		}
		if len(errorsCh) != 1 {
			t.Fatalf("expected 1 error, got %d", len(errorsCh))
		}
		gotErr := <-errorsCh
		errWithPos, ok := gotErr.(ErrorWithBinlogPosition)
		if !ok {
			t.Fatalf("expected ErrorWithBinlogPosition, got %T (%v)", gotErr, gotErr)
		}
		if errWithPos.BinlogPosition != expectedPos {
			t.Errorf("error BinlogPosition = %+v, want %+v", errWithPos.BinlogPosition, expectedPos)
		}
	})
}

func TestOnRowMultiRowInsert(t *testing.T) {
	pos := mysql.Position{Name: "mysql-bin.000010", Pos: 400}
	expectedPos := MysqlBinlogPosition{Name: "mysql-bin.000010", Position: 400}
	table := &schema.Table{
		Schema: "app",
		Name:   "users",
		Columns: []schema.TableColumn{
			{Name: "id", Type: schema.TYPE_NUMBER},
			{Name: "name", Type: schema.TYPE_STRING},
		},
	}

	eh, events, errorsCh := newTestRowsEventHandler(pos)
	err := eh.OnRow(&canal.RowsEvent{
		Table:  table,
		Action: canal.InsertAction,
		Rows: [][]any{
			{int64(1), "alice"},
			{int64(2), "bob"},
			{int64(3), "charlie"},
		},
	})
	if err != nil {
		t.Fatalf("OnRow returned unexpected error: %v", err)
	}
	if len(errorsCh) != 0 {
		t.Fatalf("expected 0 errors, got %d: %v", len(errorsCh), <-errorsCh)
	}
	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d", len(events))
	}

	expectedRows := []map[string]any{
		{"id": int64(1), "name": "alice"},
		{"id": int64(2), "name": "bob"},
		{"id": int64(3), "name": "charlie"},
	}

	for i, wantRow := range expectedRows {
		ev := <-events
		if ev.BinlogPosition != expectedPos {
			t.Errorf("event[%d].BinlogPosition = %+v, want %+v", i, ev.BinlogPosition, expectedPos)
		}
		if ev.Table != (MysqlBinlogTable{Schema: "app", Name: "users"}) {
			t.Errorf("event[%d].Table = %+v, want app.users", i, ev.Table)
		}
		if !reflect.DeepEqual(ev.Insert, wantRow) {
			t.Errorf("event[%d].Insert = %#v, want %#v", i, ev.Insert, wantRow)
		}
		if ev.Update != nil || ev.Delete != nil {
			t.Errorf("event[%d] expected only Insert to be populated, got Update=%+v Delete=%+v", i, ev.Update, ev.Delete)
		}
	}
}

func TestOnRowMultiRowUpdate(t *testing.T) {
	pos := mysql.Position{Name: "mysql-bin.000011", Pos: 500}
	expectedPos := MysqlBinlogPosition{Name: "mysql-bin.000011", Position: 500}
	table := &schema.Table{
		Schema: "app",
		Name:   "users",
		Columns: []schema.TableColumn{
			{Name: "id", Type: schema.TYPE_NUMBER},
			{Name: "name", Type: schema.TYPE_STRING},
		},
	}

	t.Run("multiple row pairs emit matching updates in order", func(t *testing.T) {
		eh, events, errorsCh := newTestRowsEventHandler(pos)
		err := eh.OnRow(&canal.RowsEvent{
			Table:  table,
			Action: canal.UpdateAction,
			Rows: [][]any{
				{int64(1), "alice"},
				{int64(1), "alice_updated"},
				{int64(2), "bob"},
				{int64(2), "bob_updated"},
			},
		})
		if err != nil {
			t.Fatalf("OnRow returned unexpected error: %v", err)
		}
		if len(errorsCh) != 0 {
			t.Fatalf("expected 0 errors, got %d: %v", len(errorsCh), <-errorsCh)
		}
		if len(events) != 2 {
			t.Fatalf("expected 2 events, got %d", len(events))
		}

		expectedUpdates := []MysqlBinlogRowUpdate{
			{
				Old: map[string]any{"id": int64(1), "name": "alice"},
				New: map[string]any{"id": int64(1), "name": "alice_updated"},
			},
			{
				Old: map[string]any{"id": int64(2), "name": "bob"},
				New: map[string]any{"id": int64(2), "name": "bob_updated"},
			},
		}

		for i, wantUpdate := range expectedUpdates {
			ev := <-events
			if ev.BinlogPosition != expectedPos {
				t.Errorf("event[%d].BinlogPosition = %+v, want %+v", i, ev.BinlogPosition, expectedPos)
			}
			if ev.Update == nil {
				t.Fatalf("event[%d].Update is nil", i)
			}
			if !reflect.DeepEqual(*ev.Update, wantUpdate) {
				t.Errorf("event[%d].Update = %#v, want %#v", i, *ev.Update, wantUpdate)
			}
			if ev.Insert != nil || ev.Delete != nil {
				t.Errorf("event[%d] expected only Update to be populated, got Insert=%+v Delete=%+v", i, ev.Insert, ev.Delete)
			}
		}
	})

	for _, oddRows := range [][][]any{
		{{int64(1), "only_one"}},
		{{int64(1), "a"}, {int64(1), "b"}, {int64(2), "dangling"}},
	} {
		t.Run(fmt.Sprintf("odd row count %d emits ErrorWithBinlogPosition without panic", len(oddRows)), func(t *testing.T) {
			eh, events, errorsCh := newTestRowsEventHandler(pos)
			err := eh.OnRow(&canal.RowsEvent{
				Table:  table,
				Action: canal.UpdateAction,
				Rows:   oddRows,
			})
			if err != nil {
				t.Fatalf("OnRow returned unexpected error: %v", err)
			}
			if len(events) != 0 {
				t.Fatalf("expected 0 events, got %d", len(events))
			}
			if len(errorsCh) != 1 {
				t.Fatalf("expected 1 error, got %d", len(errorsCh))
			}

			gotErr := <-errorsCh
			errWithPos, ok := gotErr.(ErrorWithBinlogPosition)
			if !ok {
				t.Fatalf("expected ErrorWithBinlogPosition, got %T (%v)", gotErr, gotErr)
			}
			if errWithPos.BinlogPosition != expectedPos {
				t.Errorf("error BinlogPosition = %+v, want %+v", errWithPos.BinlogPosition, expectedPos)
			}
		})
	}
}

func TestOnRowMultiRowDelete(t *testing.T) {
	pos := mysql.Position{Name: "mysql-bin.000012", Pos: 600}
	expectedPos := MysqlBinlogPosition{Name: "mysql-bin.000012", Position: 600}
	table := &schema.Table{
		Schema: "app",
		Name:   "users",
		Columns: []schema.TableColumn{
			{Name: "id", Type: schema.TYPE_NUMBER},
			{Name: "name", Type: schema.TYPE_STRING},
		},
	}

	eh, events, errorsCh := newTestRowsEventHandler(pos)
	err := eh.OnRow(&canal.RowsEvent{
		Table:  table,
		Action: canal.DeleteAction,
		Rows: [][]any{
			{int64(10), "d1"},
			{int64(20), "d2"},
			{int64(30), "d3"},
		},
	})
	if err != nil {
		t.Fatalf("OnRow returned unexpected error: %v", err)
	}
	if len(errorsCh) != 0 {
		t.Fatalf("expected 0 errors, got %d: %v", len(errorsCh), <-errorsCh)
	}
	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d", len(events))
	}

	expectedRows := []map[string]any{
		{"id": int64(10), "name": "d1"},
		{"id": int64(20), "name": "d2"},
		{"id": int64(30), "name": "d3"},
	}

	for i, wantRow := range expectedRows {
		ev := <-events
		if ev.BinlogPosition != expectedPos {
			t.Errorf("event[%d].BinlogPosition = %+v, want %+v", i, ev.BinlogPosition, expectedPos)
		}
		if !reflect.DeepEqual(ev.Delete, wantRow) {
			t.Errorf("event[%d].Delete = %#v, want %#v", i, ev.Delete, wantRow)
		}
		if ev.Insert != nil || ev.Update != nil {
			t.Errorf("event[%d] expected only Delete to be populated, got Insert=%+v Update=%+v", i, ev.Insert, ev.Update)
		}
	}
}

func TestOnRowEmptyRows(t *testing.T) {
	pos := mysql.Position{Name: "mysql-bin.000013", Pos: 700}
	table := &schema.Table{
		Schema: "app",
		Name:   "users",
		Columns: []schema.TableColumn{
			{Name: "id", Type: schema.TYPE_NUMBER},
		},
	}

	actions := []string{canal.InsertAction, canal.UpdateAction, canal.DeleteAction}
	for _, action := range actions {
		t.Run(action, func(t *testing.T) {
			eh, events, errorsCh := newTestRowsEventHandler(pos)
			err := eh.OnRow(&canal.RowsEvent{
				Table:  table,
				Action: action,
				Rows:   [][]any{},
			})
			if err != nil {
				t.Fatalf("OnRow returned unexpected error: %v", err)
			}
			if len(events) != 0 {
				t.Fatalf("expected 0 events, got %d", len(events))
			}
			if len(errorsCh) != 0 {
				t.Fatalf("expected 0 errors, got %d: %v", len(errorsCh), <-errorsCh)
			}
		})
	}
}

func TestOnRowNilCanalFallback(t *testing.T) {
	table := &schema.Table{
		Schema: "app",
		Name:   "users",
		Columns: []schema.TableColumn{
			{Name: "id", Type: schema.TYPE_NUMBER},
		},
	}

	events := make(chan MysqlBinlogChangeEvent, 1)
	errorsCh := make(chan error, 1)
	eh := &canalEventHandler{
		events: events,
		errors: errorsCh,
	}

	if err := eh.OnRow(&canal.RowsEvent{
		Table:  table,
		Action: canal.InsertAction,
		Rows:   [][]any{{int64(42)}},
	}); err != nil {
		t.Fatalf("OnRow returned unexpected error: %v", err)
	}
	if len(errorsCh) != 0 {
		t.Fatalf("expected 0 errors, got %d", len(errorsCh))
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	ev := <-events
	if ev.BinlogPosition != (MysqlBinlogPosition{}) {
		t.Errorf("expected zero BinlogPosition, got %+v", ev.BinlogPosition)
	}
	if ev.Insert["id"] != int64(42) {
		t.Errorf("Insert[id] = %#v, want 42", ev.Insert["id"])
	}
}
