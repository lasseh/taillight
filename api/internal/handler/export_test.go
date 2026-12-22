package handler

import (
	"context"
	"encoding/csv"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lasseh/taillight/internal/model"
)

// pagedStore serves full pages forever, or fails from page failAt on.
type pagedStore struct {
	failAt int
	page   int
}

func (s *pagedStore) ListSrvlogs(_ context.Context, _ model.SrvlogFilter, _ *model.Cursor, limit int) ([]model.SrvlogEvent, *model.Cursor, error) {
	s.page++
	if s.page == s.failAt {
		return nil, nil, errors.New("connection lost")
	}
	return make([]model.SrvlogEvent, limit), &model.Cursor{ReceivedAt: time.Now(), ID: 1}, nil
}

func getExport(t *testing.T, store *pagedStore) (int, string, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(NewExportHandler(store, nil, nil).ExportSrvlogs))
	defer srv.Close()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet,
		srv.URL+"/?from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // test
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), err
}

func TestExport_SaysWhenTheRowLimitCutsIt(t *testing.T) {
	_, body, err := getExport(t, &pagedStore{})
	if err != nil {
		t.Fatal(err)
	}
	records, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	if err != nil {
		t.Fatalf("the note must keep the file valid CSV: %v", err)
	}
	if want := exportMaxRows + 2; len(records) != want {
		t.Errorf("got %d records, want header, %d rows and a note", len(records), exportMaxRows)
	}
	if last := records[len(records)-1][0]; !strings.HasPrefix(last, "INCOMPLETE") {
		t.Errorf("last row starts %q, want a note that the file is incomplete", last)
	}
}

func TestExport_FailsVisibly(t *testing.T) {
	status, body, err := getExport(t, &pagedStore{failAt: 1})
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusInternalServerError || !strings.Contains(body, "query_failed") {
		t.Errorf("failure on the first page = %d %s, want a 500", status, body)
	}

	_, _, err = getExport(t, &pagedStore{failAt: 3})
	if err == nil {
		t.Error("the download ended normally although a later page failed")
	}
}
