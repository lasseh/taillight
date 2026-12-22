package handler

import (
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lasseh/taillight/internal/model"
)

const (
	exportPageSize = 1000
	exportMaxRows  = 100_000
	exportMaxSpan  = 30 * 24 * time.Hour // 30 days.
	// exportPageDL is the write deadline per page. It also runs while the page
	// is queried, which statement_timeout allows 60 seconds.
	exportPageDL = 90 * time.Second
)

// ExportSrvlogStore is the subset of SrvlogStore needed for export.
type ExportSrvlogStore interface {
	ListSrvlogs(ctx context.Context, f model.SrvlogFilter, cursor *model.Cursor, limit int) ([]model.SrvlogEvent, *model.Cursor, error)
}

// ExportNetlogStore is the subset of NetlogStore needed for export.
type ExportNetlogStore interface {
	ListNetlogs(ctx context.Context, f model.NetlogFilter, cursor *model.Cursor, limit int) ([]model.NetlogEvent, *model.Cursor, error)
}

// ExportAppLogStore is the subset of AppLogStore needed for export.
type ExportAppLogStore interface {
	ListAppLogs(ctx context.Context, f model.AppLogFilter, cursor *model.Cursor, limit int) ([]model.AppLogEvent, *model.Cursor, error)
}

// ExportHandler serves CSV export endpoints for all log types.
type ExportHandler struct {
	srvlog ExportSrvlogStore
	netlog ExportNetlogStore
	applog ExportAppLogStore
}

// NewExportHandler creates a new ExportHandler.
func NewExportHandler(srvlog ExportSrvlogStore, netlog ExportNetlogStore, applog ExportAppLogStore) *ExportHandler {
	return &ExportHandler{srvlog: srvlog, netlog: netlog, applog: applog}
}

// ExportSrvlogs handles GET /api/v1/srvlog/export.
func (h *ExportHandler) ExportSrvlogs(w http.ResponseWriter, r *http.Request) {
	filter, err := model.ParseSrvlogFilter(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_filter", err.Error())
		return
	}
	if err := validateExportTimeRange(filter.From, filter.To); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_time_range", err.Error())
		return
	}
	exportCSV(w, r, exportFilename("srvlog", filter.Hostname), srvlogCSVHeader, srvlogToRecord,
		func(ctx context.Context, cursor *model.Cursor) ([]model.SrvlogEvent, *model.Cursor, error) {
			return h.srvlog.ListSrvlogs(ctx, filter, cursor, exportPageSize)
		})
}

// ExportNetlogs handles GET /api/v1/netlog/export.
func (h *ExportHandler) ExportNetlogs(w http.ResponseWriter, r *http.Request) {
	filter, err := model.ParseNetlogFilter(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_filter", err.Error())
		return
	}
	if err := validateExportTimeRange(filter.From, filter.To); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_time_range", err.Error())
		return
	}
	exportCSV(w, r, exportFilename("netlog", filter.Hostname), srvlogCSVHeader, netlogToRecord,
		func(ctx context.Context, cursor *model.Cursor) ([]model.NetlogEvent, *model.Cursor, error) {
			return h.netlog.ListNetlogs(ctx, filter, cursor, exportPageSize)
		})
}

// ExportAppLogs handles GET /api/v1/applog/export.
func (h *ExportHandler) ExportAppLogs(w http.ResponseWriter, r *http.Request) {
	filter, err := model.ParseAppLogFilter(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_filter", err.Error())
		return
	}
	if err := validateExportTimeRange(filter.From, filter.To); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_time_range", err.Error())
		return
	}
	exportCSV(w, r, exportFilename("applog", filter.Service), applogCSVHeader, applogToRecord,
		func(ctx context.Context, cursor *model.Cursor) ([]model.AppLogEvent, *model.Cursor, error) {
			return h.applog.ListAppLogs(ctx, filter, cursor, exportPageSize)
		})
}

// exportCSV streams the pages list returns, newest events first. An incomplete
// file must not pass for a complete one: when exportMaxRows cuts it short the
// last row says so, and an error after the first page breaks the connection,
// so the download fails.
func exportCSV[E any](
	w http.ResponseWriter, r *http.Request, filename string, header []string, record func(*E) []string,
	list func(context.Context, *model.Cursor) ([]E, *model.Cursor, error),
) {
	rc := http.NewResponseController(w)
	cw := csv.NewWriter(w)
	var cursor *model.Cursor
	for total := 0; ; {
		_ = rc.SetWriteDeadline(time.Now().Add(exportPageDL))

		events, next, err := list(r.Context(), cursor)
		if err != nil {
			gone := isClientGone(r)
			if !gone {
				LoggerFromContext(r.Context()).Error("export failed", "file", filename, "rows_sent", total, "err", err)
			}
			if total > 0 {
				panic(http.ErrAbortHandler)
			}
			if !gone {
				writeError(w, http.StatusInternalServerError, "query_failed", "failed to export events")
			}
			return
		}

		if total == 0 {
			setExportHeaders(w, filename)
			cw.Write(header) //nolint:errcheck // CSV write to response; errors caught by Flush.
		}
		for i := range events {
			cw.Write(record(&events[i])) //nolint:errcheck // CSV write to response; errors caught by Flush.
		}
		total += len(events)
		if next != nil && total >= exportMaxRows {
			note := make([]string, len(header))
			note[0] = fmt.Sprintf("INCOMPLETE: only the newest %d events are included, export a shorter time range", total)
			cw.Write(note) //nolint:errcheck // CSV write to response; errors caught by Flush.
			next = nil
		}
		cw.Flush()
		if cw.Error() != nil {
			panic(http.ErrAbortHandler)
		}
		if next == nil {
			return
		}
		cursor = next
	}
}

// validateExportTimeRange checks that from and to are both set and within the max span.
func validateExportTimeRange(from, to *time.Time) error {
	if from == nil || to == nil {
		return fmt.Errorf("both 'from' and 'to' query parameters are required for export")
	}
	if to.Before(*from) {
		return fmt.Errorf("'to' must be after 'from'")
	}
	if to.Sub(*from) > exportMaxSpan {
		return fmt.Errorf("time range must not exceed 30 days")
	}
	return nil
}

// setExportHeaders sets Content-Type and Content-Disposition for a CSV download.
func setExportHeaders(w http.ResponseWriter, filename string) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
}

// exportFilename generates a download filename like "srvlog-web01-2026-04-10T14-30-00Z.csv".
func exportFilename(logType, filterHint string) string {
	ts := time.Now().UTC().Format("2006-01-02T15-04-05Z")
	if filterHint != "" {
		safe := strings.Map(func(r rune) rune {
			if r == '/' || r == '\\' || r == '"' || r == '*' {
				return '-'
			}
			return r
		}, filterHint)
		return fmt.Sprintf("%s-%s-%s.csv", logType, safe, ts)
	}
	return fmt.Sprintf("%s-%s.csv", logType, ts)
}

// CSV column definitions.

var srvlogCSVHeader = []string{
	"id", "received_at", "reported_at", "hostname", "fromhost_ip",
	"programname", "msgid", "severity", "severity_label",
	"facility", "facility_label", "syslogtag", "message",
}

func srvlogToRecord(e *model.SrvlogEvent) []string {
	return []string{
		strconv.FormatInt(e.ID, 10),
		e.ReceivedAt.Format(time.RFC3339Nano),
		e.ReportedAt.Format(time.RFC3339Nano),
		e.Hostname,
		e.FromhostIP,
		e.Programname,
		e.MsgID,
		strconv.Itoa(e.Severity),
		e.SeverityLabel,
		strconv.Itoa(e.Facility),
		e.FacilityLabel,
		e.SyslogTag,
		e.Message,
	}
}

func netlogToRecord(e *model.NetlogEvent) []string {
	return []string{
		strconv.FormatInt(e.ID, 10),
		e.ReceivedAt.Format(time.RFC3339Nano),
		e.ReportedAt.Format(time.RFC3339Nano),
		e.Hostname,
		e.FromhostIP,
		e.Programname,
		e.MsgID,
		strconv.Itoa(e.Severity),
		e.SeverityLabel,
		strconv.Itoa(e.Facility),
		e.FacilityLabel,
		e.SyslogTag,
		e.Message,
	}
}

var applogCSVHeader = []string{
	"id", "received_at", "timestamp", "level", "service",
	"component", "host", "msg", "source", "attrs",
}

func applogToRecord(e *model.AppLogEvent) []string {
	return []string{
		strconv.FormatInt(e.ID, 10),
		e.ReceivedAt.Format(time.RFC3339Nano),
		e.Timestamp.Format(time.RFC3339Nano),
		e.Level,
		e.Service,
		e.Component,
		e.Host,
		e.Msg,
		e.Source,
		string(e.Attrs),
	}
}
