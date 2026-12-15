package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log"
	"log/slog"
	"math/bits"
	"net"
	"strconv"
	"strings"

	"github.com/go-mysql-org/go-mysql/canal"
	"github.com/go-mysql-org/go-mysql/mysql"
	"github.com/go-mysql-org/go-mysql/schema"
)

type MysqlBinlogPosition struct {
	Name     string `json:"name"`
	Position uint32 `json:"position"`
}

type MysqlBinlogRowUpdate struct {
	Old map[string]any `json:"old"`
	New map[string]any `json:"new"`
}

type MysqlBinlogTable struct {
	Schema string `json:"schema"`
	Name   string `json:"name"`
}

type MysqlBinlogChangeEvent struct {
	BinlogPosition MysqlBinlogPosition   `json:"binlogPosition"`
	Table          MysqlBinlogTable      `json:"table"`
	Insert         map[string]any        `json:"insert,omitempty"`
	Update         *MysqlBinlogRowUpdate `json:"update,omitempty"`
	Delete         map[string]any        `json:"delete,omitempty"`
}

type canalEventHandler struct {
	canal.DummyEventHandler
	canal          *canal.Canal
	syncedPosition func() mysql.Position
	events         chan<- MysqlBinlogChangeEvent
	errors         chan<- error
}

func (eh *canalEventHandler) getSyncedPosition() mysql.Position {
	if eh.syncedPosition != nil {
		return eh.syncedPosition()
	}
	if eh.canal != nil {
		return eh.canal.SyncedPosition()
	}
	return mysql.Position{}
}

type ErrorWithBinlogPosition struct {
	message        string
	BinlogPosition MysqlBinlogPosition
}

func (e ErrorWithBinlogPosition) Error() string {
	return e.message
}

func NewErrorWithBinlogPosition(message string, binlogPosition MysqlBinlogPosition) ErrorWithBinlogPosition {
	return ErrorWithBinlogPosition{
		message:        message,
		BinlogPosition: binlogPosition,
	}
}

func (eh *canalEventHandler) OnRow(event *canal.RowsEvent) error {
	binlogPosition := eh.getSyncedPosition()
	mysqlBinLogPosition := MysqlBinlogPosition{
		Name:     binlogPosition.Name,
		Position: binlogPosition.Pos,
	}

	parseRow := func(row []any) (map[string]any, error) {
		parsedRow := make(map[string]any)
		for idx, column := range event.Table.Columns {
			switch column.Type {
			case schema.TYPE_ENUM:
				if column.EnumValues == nil {
					return nil, NewErrorWithBinlogPosition("Received binlog event for enum, but could not find the corresponding string values", mysqlBinLogPosition)
				}

				if row[idx] == nil {
					parsedRow[column.Name] = nil
					continue
				}

				enumValue, ok := row[idx].(int64)
				if !ok {
					return nil, NewErrorWithBinlogPosition("Received binlog event for enum, but could not parse the value as int64", mysqlBinLogPosition)
				}

				if enumValue == 0 {
					parsedRow[column.Name] = ""
					continue
				}

				if enumValue < 0 || enumValue > int64(len(column.EnumValues)) {
					return nil, NewErrorWithBinlogPosition("Received binlog event for enum, but the int value is out of range", mysqlBinLogPosition)
				}

				parsedRow[column.Name] = column.EnumValues[enumValue-1]
				continue
			case schema.TYPE_SET:
				if column.SetValues == nil {
					return nil, NewErrorWithBinlogPosition("Received binlog event for set, but could not find the corresponding string values", mysqlBinLogPosition)
				}

				if row[idx] == nil {
					parsedRow[column.Name] = nil
					continue
				}

				setValue, ok := row[idx].(int64)
				if !ok {
					return nil, NewErrorWithBinlogPosition("Received binlog event for set, but could not parse the value as int64", mysqlBinLogPosition)
				}

				if setValue < 0 {
					return nil, NewErrorWithBinlogPosition("Received binlog event for set, but the int value is out of range", mysqlBinLogPosition)
				}

				uSetValue := uint64(setValue)
				if len(column.SetValues) < 64 && uSetValue >= (uint64(1)<<uint(len(column.SetValues))) {
					return nil, NewErrorWithBinlogPosition("Received binlog event for set, but the int value is out of range", mysqlBinLogPosition)
				}

				setValues := make([]string, 0, bits.OnesCount64(uSetValue))
				for i := 0; i < len(column.SetValues) && i < 64; i++ {
					if uSetValue&(uint64(1)<<uint(i)) != 0 {
						setValues = append(setValues, column.SetValues[i])
					}
				}

				parsedRow[column.Name] = setValues
				continue
			}

			parsedRow[column.Name] = row[idx]
		}
		return parsedRow, nil
	}

	table := MysqlBinlogTable{
		Schema: event.Table.Schema,
		Name:   event.Table.Name,
	}

	switch event.Action {
	case canal.InsertAction:
		for _, row := range event.Rows {
			parsedRow, err := parseRow(row)
			if err != nil {
				eh.errors <- err
				return nil
			}

			eh.events <- MysqlBinlogChangeEvent{
				BinlogPosition: mysqlBinLogPosition,
				Table:          table,
				Insert:         parsedRow,
			}
		}
	case canal.UpdateAction:
		if len(event.Rows)%2 != 0 {
			eh.errors <- NewErrorWithBinlogPosition("Received update binlog event with odd number of rows", mysqlBinLogPosition)
			return nil
		}

		for i := 0; i+1 < len(event.Rows); i += 2 {
			oldRow, err := parseRow(event.Rows[i])
			if err != nil {
				eh.errors <- err
				return nil
			}

			newRow, err := parseRow(event.Rows[i+1])
			if err != nil {
				eh.errors <- err
				return nil
			}

			eh.events <- MysqlBinlogChangeEvent{
				BinlogPosition: mysqlBinLogPosition,
				Table:          table,
				Update: &MysqlBinlogRowUpdate{
					Old: oldRow,
					New: newRow,
				},
			}
		}
	case canal.DeleteAction:
		for _, row := range event.Rows {
			parsedRow, err := parseRow(row)
			if err != nil {
				eh.errors <- err
				return nil
			}

			eh.events <- MysqlBinlogChangeEvent{
				BinlogPosition: mysqlBinLogPosition,
				Table:          table,
				Delete:         parsedRow,
			}
		}
	}

	return nil
}

func (eh *canalEventHandler) String() string {
	return "canalEventHandler"
}

type channelLogHandler struct {
	ch chan<- string
}

func (h *channelLogHandler) Write(b []byte) (n int, err error) {
	h.ch <- string(b)
	return len(b), nil
}

func newChannelLogger(ch chan<- string, opts *slog.HandlerOptions) *slog.Logger {
	handler := slog.NewTextHandler(&channelLogHandler{ch}, opts)
	return slog.New(handler)
}

type MysqlBinlogSyncer struct {
	canal         *canal.Canal
	binlogEvents  chan MysqlBinlogChangeEvent
	binlogErrors  chan error
	loggingEvents chan string
}

// newTLSConfig verifies the server certificate against ca (the system roots if
// empty) and serverName (the hostname if empty).
func newTLSConfig(c MysqlBinlogTLSConfig, hostname string) (*tls.Config, error) {
	tlsConfig := &tls.Config{ServerName: c.ServerName}
	if tlsConfig.ServerName == "" {
		tlsConfig.ServerName = hostname
	}
	if c.CA != "" {
		tlsConfig.RootCAs = x509.NewCertPool()
		if !tlsConfig.RootCAs.AppendCertsFromPEM([]byte(c.CA)) {
			return nil, errors.New("tls.ca contains no valid PEM certificate")
		}
	}
	return tlsConfig, nil
}

func NewSyncer(config MysqlBinlogConfig) (*MysqlBinlogSyncer, error) {
	loggingEvents := make(chan string, 100)

	// Accept IPv6 literals with or without brackets ("::1" or "[::1]").
	host := strings.Trim(config.Hostname, "[]")

	canalCfg := canal.NewDefaultConfig()
	canalCfg.Addr = net.JoinHostPort(host, strconv.Itoa(int(config.Port)))
	canalCfg.User = config.Username
	canalCfg.Password = config.Password
	canalCfg.Charset = "utf8mb4"
	canalCfg.IncludeTableRegex = config.TableRegexes
	canalCfg.ParseTime = true
	canalCfg.Dump = canal.DumpConfig{}
	canalCfg.Logger = newChannelLogger(loggingEvents, &slog.HandlerOptions{Level: slog.LevelInfo})
	if config.TLS != nil {
		tlsConfig, err := newTLSConfig(*config.TLS, host)
		if err != nil {
			return nil, err
		}
		canalCfg.TLSConfig = tlsConfig
	}

	c, err := canal.NewCanal(canalCfg)
	if err != nil {
		return nil, err
	}
	binlogEvents := make(chan MysqlBinlogChangeEvent)
	binlogErrors := make(chan error)

	eventHandler := &canalEventHandler{
		canal:  c,
		errors: binlogErrors,
		events: binlogEvents,
	}
	c.SetEventHandler(eventHandler)

	var mysqlPosition mysql.Position
	if config.BinlogPosition == nil {
		masterPos, err := c.GetMasterPos()
		if err != nil {
			return nil, err
		}

		mysqlPosition = masterPos
	} else {
		mysqlPosition = *config.BinlogPosition
	}

	go func() {
		err := c.RunFrom(mysqlPosition)
		if err != nil {
			log.Printf("got error: %v", err)
		}
	}()

	return &MysqlBinlogSyncer{
		canal:         c,
		binlogEvents:  binlogEvents,
		binlogErrors:  binlogErrors,
		loggingEvents: loggingEvents,
	}, nil
}

func (s *MysqlBinlogSyncer) ChangeEvents() <-chan MysqlBinlogChangeEvent {
	return s.binlogEvents
}

func (s *MysqlBinlogSyncer) Errors() <-chan error {
	return s.binlogErrors
}

func (s *MysqlBinlogSyncer) LogEvents() <-chan string {
	return s.loggingEvents
}

func (s *MysqlBinlogSyncer) Close() {
	s.canal.Close()
	close(s.binlogEvents)
	close(s.loggingEvents)
}
