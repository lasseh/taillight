package main

import (
	"encoding/json"
	"log/slog"
	"time"

	"github.com/lasseh/taillight/internal/model"
	"github.com/lasseh/taillight/pkg/logshipper"
)

// parseLine attempts to parse a line as JSON. If that fails, it treats the line
// as plain text with INFO level and the current time.
func parseLine(line string) slog.Record {
	var m map[string]any
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		return plainRecord(line)
	}
	return jsonRecord(m)
}

// lineRecord turns a line into a record. A truncated line is no longer the
// JSON or text its writer sent, so instead of parsing it, it ships as a WARN
// record with truncated=true: a cut ERROR line must not arrive as plain INFO.
func lineRecord(line string, truncated bool) slog.Record {
	if !truncated {
		return parseLine(line)
	}
	r := slog.NewRecord(time.Now(), slog.LevelWarn, line, 0)
	r.AddAttrs(slog.Bool("truncated", true))
	return r
}

func plainRecord(line string) slog.Record {
	r := slog.NewRecord(time.Now(), slog.LevelInfo, line, 0)
	return r
}

func jsonRecord(m map[string]any) slog.Record {
	ts := extractTime(m)
	level := extractLevel(m)
	msg := extractString(m, "msg", "message")

	r := slog.NewRecord(ts, level, msg, 0)

	for k, v := range m {
		r.AddAttrs(slog.Any(k, v))
	}

	return r
}

// The extract functions remove a key only when they understand its value; any
// other value ships as an attribute instead of disappearing.

// extractTime reads an RFC 3339 string, or a number as pino writes it:
// milliseconds since 1970, or seconds when it is too small for that.
func extractTime(m map[string]any) time.Time {
	for _, key := range []string{"time", "timestamp"} {
		switch v := m[key].(type) {
		case string:
			// RFC3339 also accepts fractional seconds when parsing.
			if t, err := time.Parse(time.RFC3339, v); err == nil {
				delete(m, key)
				return t
			}
		case float64:
			if v < 1e9 { // before 2001 as seconds, 1970 as milliseconds
				continue
			}
			if v < 1e11 {
				v *= 1000
			}
			if v > 1e14 { // microseconds or finer
				continue
			}
			delete(m, key)
			return time.UnixMilli(int64(v))
		}
	}
	return time.Now()
}

// slogLevels maps the server's canonical level names to slog levels.
var slogLevels = map[string]slog.Level{
	"DEBUG": slog.LevelDebug,
	"INFO":  slog.LevelInfo,
	"WARN":  slog.LevelWarn,
	"ERROR": slog.LevelError,
	"FATAL": logshipper.LevelFatal,
}

// levelFromName reads every level name the ingest API accepts.
func levelFromName(name string) (slog.Level, bool) {
	canon, _ := model.NormalizeLevel(name)
	level, ok := slogLevels[canon]
	return level, ok
}

// extractLevel reads a level name, or one of the numbers pino and bunyan
// write: 10 trace, 20 debug, 30 info, 40 warn, 50 error, 60 fatal.
func extractLevel(m map[string]any) slog.Level {
	level, ok := slog.LevelInfo, false
	switch v := m["level"].(type) {
	case string:
		level, ok = levelFromName(v)
	case float64:
		ok = v >= 10 && v < 70
		switch {
		case v >= 60:
			level = logshipper.LevelFatal
		case v >= 50:
			level = slog.LevelError
		case v >= 40:
			level = slog.LevelWarn
		case v >= 30:
			level = slog.LevelInfo
		default:
			level = slog.LevelDebug
		}
	}
	if !ok {
		return slog.LevelInfo
	}
	delete(m, "level")
	return level
}

func extractString(m map[string]any, keys ...string) string {
	for _, key := range keys {
		if s, ok := m[key].(string); ok {
			delete(m, key)
			return s
		}
	}
	return ""
}
