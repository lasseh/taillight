package analyzer

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/lasseh/taillight/internal/model"
	"github.com/lasseh/taillight/internal/ollama"
)

// stubStore is a no-op Store impl that returns canned data for gather tests.
// Only fields touched by the test under exercise need to be populated.
type stubStore struct {
	sevComparison model.SeverityComparison
}

func (s stubStore) GetTopMsgIDs(context.Context, model.AnalysisScope, time.Time, int) ([]model.MsgIDCount, error) {
	return nil, nil
}

func (s stubStore) GetSeverityComparison(context.Context, model.AnalysisScope, time.Time, time.Time) (model.SeverityComparison, error) {
	// Return a deep-enough copy that the analyzer can mutate without
	// affecting the next call.
	out := model.SeverityComparison{Levels: make([]model.SeverityLevelComparison, len(s.sevComparison.Levels))}
	copy(out.Levels, s.sevComparison.Levels)
	return out, nil
}

func (s stubStore) GetTopErrorHosts(context.Context, model.AnalysisScope, time.Time, int) ([]model.HostErrorCount, error) {
	return nil, nil
}

func (s stubStore) GetNewMsgIDs(context.Context, model.AnalysisScope, time.Time, time.Time) ([]string, error) {
	return nil, nil
}

func (s stubStore) GetEventClusters(context.Context, model.AnalysisScope, time.Time, int, int) ([]model.EventCluster, error) {
	return nil, nil
}

func (s stubStore) GetMsgIDSamples(context.Context, model.AnalysisScope, time.Time, []string, int) (map[string][]model.SampleMessage, error) {
	return nil, nil
}

func (s stubStore) GetTopPrograms(context.Context, model.AnalysisScope, time.Time, int) ([]model.ProgramCount, error) {
	return nil, nil
}

func (s stubStore) GetTopFacilities(context.Context, model.AnalysisScope, time.Time, int) ([]model.FacilityCount, error) {
	return nil, nil
}

func (s stubStore) GetVolumeTimeline(context.Context, model.AnalysisScope, time.Time, time.Time, int) ([]model.AnalysisVolumeBucket, error) {
	return nil, nil
}

func (s stubStore) LookupJuniperRefs(context.Context, []string) (map[string]model.JuniperNetlogRef, error) {
	return nil, nil
}

func (s stubStore) GetAppLogServiceStats(context.Context, model.AnalysisScope, time.Time, time.Time) ([]model.AppLogServiceStats, error) {
	return nil, nil
}

func (s stubStore) GetAppLogTopTemplates(context.Context, time.Time, time.Time, []string, int, int) ([]model.AppLogTemplate, error) {
	return nil, nil
}

func (s stubStore) GetAppLogNewTemplates(context.Context, model.AnalysisScope, time.Time, time.Time) ([]model.AppLogTemplate, error) {
	return nil, nil
}

func (s stubStore) GetAppLogTemplateSamples(context.Context, time.Time, time.Time, []model.AppLogTemplateKey, int) (map[model.AppLogTemplateKey]model.AppLogSample, error) {
	return nil, nil
}

func (s stubStore) GetAppLogVolumeTimeline(context.Context, model.AnalysisScope, time.Time, time.Time, int) ([]model.AnalysisVolumeBucket, error) {
	return nil, nil
}

func (s stubStore) GetAppLogHygiene(context.Context, model.AnalysisScope, time.Time, float64, int64, int) (model.AppLogHygiene, error) {
	return model.AppLogHygiene{}, nil
}

// TestSparklineMath spot-checks the ceil-scaling behavior. The crucial
// property: the single max value in the input must map to the tallest
// block, and zeros must map to the blank cell — otherwise the model
// can't distinguish "quiet hour" from "low activity".
func TestSparklineMath(t *testing.T) {
	cases := []struct {
		name string
		in   []int64
		want string
	}{
		{name: "empty", in: nil, want: ""},
		{name: "all zero", in: []int64{0, 0, 0}, want: "   "},
		{name: "single peak", in: []int64{0, 0, 100, 0}, want: "  █ "},
		{name: "monotonic ramp", in: []int64{1, 2, 3, 4, 5, 6, 7, 8}, want: "▁▂▃▄▅▆▇█"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sparkline(tc.in)
			if got != tc.want {
				t.Errorf("sparkline(%v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestPickBucketMinutes ensures the period → bucket mapping stays within
// the readable cell-count range (12–72 cells) across the supported
// periods. A regression here would either crush the sparkline to a few
// cells (loses signal) or balloon it past comprehension.
func TestPickBucketMinutes(t *testing.T) {
	cases := []struct {
		period time.Duration
		bucket int
		cells  int // period / bucket
	}{
		{period: 1 * time.Hour, bucket: 5, cells: 12},
		{period: 6 * time.Hour, bucket: 5, cells: 72},
		{period: 24 * time.Hour, bucket: 60, cells: 24},
		{period: 7 * 24 * time.Hour, bucket: 360, cells: 28},
		{period: 30 * 24 * time.Hour, bucket: 1440, cells: 30},
	}
	for _, tc := range cases {
		got := pickBucketMinutes(tc.period)
		if got != tc.bucket {
			t.Errorf("pickBucketMinutes(%v) = %d, want %d", tc.period, got, tc.bucket)
		}
	}
}

// TestGatherSeverityNormalization verifies that the per-day-rate normalization
// applies across window lengths, not only multi-day ones. Before the fix, a 1h
// incident window would compare "10 raw events" to "50/day baseline" and look
// quiet when the actual per-day-equivalent rate is 240 — a 4.8× spike.
func TestGatherSeverityNormalization(t *testing.T) {
	// Same input data every time: 10 raw "current" events, 50/day baseline.
	// Store baseline is already normalized to per-day; "current" arrives as
	// the raw count over the window.
	makeStore := func() stubStore {
		return stubStore{
			sevComparison: model.SeverityComparison{
				Levels: []model.SeverityLevelComparison{
					{Severity: 3, Label: "err", Current: 10, BaselineAvg: 50},
				},
			},
		}
	}

	cases := []struct {
		name             string
		period           time.Duration
		wantCurrent      float64 // per-day-equivalent rate
		wantChangePctMin float64 // inclusive lower bound (handles float jitter)
		wantChangePctMax float64
	}{
		{
			name:             "1h window: 10 events extrapolates to 240/day, ~+380% vs 50/day",
			period:           time.Hour,
			wantCurrent:      240,
			wantChangePctMin: 379,
			wantChangePctMax: 381,
		},
		{
			name:             "24h window: 10 events is 10/day, -80% vs 50/day baseline",
			period:           24 * time.Hour,
			wantCurrent:      10,
			wantChangePctMin: -81,
			wantChangePctMax: -79,
		},
		{
			name:             "7d window: 10 events over 7 days is ~1.43/day, ~-97% vs 50/day",
			period:           7 * 24 * time.Hour,
			wantCurrent:      10.0 / 7.0,
			wantChangePctMin: -98,
			wantChangePctMax: -97,
		},
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := New(makeStore(), ollama.New("", 0), Config{}, logger)
			data, err := a.gather(context.Background(), model.AnalysisScope{Feed: feedNetlog}, tc.period, time.Now().UTC())
			if err != nil {
				t.Fatalf("gather: %v", err)
			}
			if len(data.SeverityComparison.Levels) != 1 {
				t.Fatalf("expected 1 severity level, got %d", len(data.SeverityComparison.Levels))
			}
			got := data.SeverityComparison.Levels[0]
			if math.Abs(got.Current-tc.wantCurrent) > 0.01 {
				t.Errorf("Current per-day rate: got %.2f, want %.2f", got.Current, tc.wantCurrent)
			}
			if got.ChangePct < tc.wantChangePctMin || got.ChangePct > tc.wantChangePctMax {
				t.Errorf("ChangePct: got %.2f, want in [%.2f, %.2f]", got.ChangePct, tc.wantChangePctMin, tc.wantChangePctMax)
			}
		})
	}
}

// failingStore makes the three optional cross-section lookups fail so
// gather's degradation path can be exercised. The load-bearing lookups
// (top msgids, severity comparison) still succeed via the embedded stub.
type failingStore struct {
	stubStore
	err error
}

func (s failingStore) GetTopErrorHosts(context.Context, model.AnalysisScope, time.Time, int) ([]model.HostErrorCount, error) {
	return nil, s.err
}

func (s failingStore) GetNewMsgIDs(context.Context, model.AnalysisScope, time.Time, time.Time) ([]string, error) {
	return nil, s.err
}

func (s failingStore) GetEventClusters(context.Context, model.AnalysisScope, time.Time, int, int) ([]model.EventCluster, error) {
	return nil, s.err
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// TestGatherSurvivesOptionalLookupFailures pins the reason these lookups were
// made best-effort: when they were fatal, one slow query cost a production
// deployment 46 consecutive daily reports. A failing section must cost its own
// section and nothing more.
func TestGatherSurvivesOptionalLookupFailures(t *testing.T) {
	a := &Analyzer{
		store:  failingStore{err: errors.New("statement timeout")},
		logger: discardLogger(),
	}

	data, err := a.gather(context.Background(), model.AnalysisScope{Feed: feedNetlog}, 24*time.Hour, time.Now().UTC())
	if err != nil {
		t.Fatalf("gather = %v, want nil: an optional lookup must not fail the run", err)
	}
	if len(data.TopErrorHosts) != 0 || len(data.EventClusters) != 0 || len(data.NewMsgIDs) != 0 {
		t.Errorf("failed lookups should leave their sections empty, got %+v", data)
	}
	// Empty alone is ambiguous — the prompt needs to know these were empty
	// because the lookup failed, not because the period was quiet.
	for _, section := range []string{unavailableTopErrorHosts, unavailableEventClusters, unavailableNewMsgIDs} {
		if !data.Unavailable[section] {
			t.Errorf("section %q not marked unavailable after its lookup failed", section)
		}
	}
	// The rest of the gather still has to have run.
	if data.PeriodLabel != "24 hours" {
		t.Errorf("PeriodLabel = %q, want %q", data.PeriodLabel, "24 hours")
	}
}

// enrichFailingStore returns signatures (so the sample lookups run) and fails
// every enrichment lookup gather treats as best-effort.
type enrichFailingStore struct {
	stubStore
	err error
}

func (s enrichFailingStore) GetTopMsgIDs(context.Context, model.AnalysisScope, time.Time, int) ([]model.MsgIDCount, error) {
	return []model.MsgIDCount{{MsgID: "SNMP_TRAP_LINK_DOWN", Count: 3}}, nil
}

func (s enrichFailingStore) GetNewMsgIDs(context.Context, model.AnalysisScope, time.Time, time.Time) ([]string, error) {
	return []string{"BGP_PREFIX_THRESH_EXCEEDED"}, nil
}

func (s enrichFailingStore) GetMsgIDSamples(context.Context, model.AnalysisScope, time.Time, []string, int) (map[string][]model.SampleMessage, error) {
	return nil, s.err
}

func (s enrichFailingStore) GetVolumeTimeline(context.Context, model.AnalysisScope, time.Time, time.Time, int) ([]model.AnalysisVolumeBucket, error) {
	return nil, s.err
}

func (s enrichFailingStore) GetTopPrograms(context.Context, model.AnalysisScope, time.Time, int) ([]model.ProgramCount, error) {
	return nil, s.err
}

func (s enrichFailingStore) GetTopFacilities(context.Context, model.AnalysisScope, time.Time, int) ([]model.FacilityCount, error) {
	return nil, s.err
}

func (s enrichFailingStore) LookupJuniperRefs(context.Context, []string) (map[string]model.JuniperNetlogRef, error) {
	return nil, s.err
}

// TestGatherMarksEveryFailedEnrichment covers the enrichment lookups: each
// failure must be flagged, and only the lookups the feed actually runs.
func TestGatherMarksEveryFailedEnrichment(t *testing.T) {
	tests := []struct {
		feed string
		want []string
	}{
		{feedNetlog, []string{unavailableTopSamples, unavailableTimeline, unavailableNewSamples, unavailableJuniperRefs}},
		{feedSrvlog, []string{unavailableTopSamples, unavailableTimeline, unavailablePrograms, unavailableFacilities, unavailableNewSamples}},
	}
	for _, tt := range tests {
		t.Run(tt.feed, func(t *testing.T) {
			a := &Analyzer{store: enrichFailingStore{err: errors.New("statement timeout")}, logger: discardLogger()}
			data, err := a.gather(context.Background(), model.AnalysisScope{Feed: tt.feed}, 24*time.Hour, time.Now().UTC())
			if err != nil {
				t.Fatalf("gather = %v, want nil", err)
			}
			if len(data.Unavailable) != len(tt.want) {
				t.Errorf("Unavailable = %v, want exactly %v", data.Unavailable, tt.want)
			}
			for _, section := range tt.want {
				if !data.Unavailable[section] {
					t.Errorf("section %q not marked unavailable", section)
				}
			}
			if data.JuniperRefs == nil || data.NewMsgIDSamples == nil {
				t.Error("lookup maps must stay non-nil for the templates")
			}
		})
	}
}

// TestGatherPropagatesDeadContext is the other half of the contract: once the
// context is done every later step fails too, so continuing would hand the
// model a hollow data set. That case must fail loudly.
func TestGatherPropagatesDeadContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	a := &Analyzer{
		store:  failingStore{err: context.Canceled},
		logger: discardLogger(),
	}

	if _, err := a.gather(ctx, model.AnalysisScope{Feed: feedNetlog}, 24*time.Hour, time.Now().UTC()); !errors.Is(err, context.Canceled) {
		t.Fatalf("gather = %v, want context.Canceled", err)
	}
}

// TestCapNewMsgIDs covers the cut that keeps a busy day's new signatures from
// outgrowing the context: over the limit, the most severe first-observed
// samples win, name order holds within a severity, and a signature with no
// sample goes last.
func TestCapNewMsgIDs(t *testing.T) {
	samples := map[string]model.SampleMessage{
		"A_INFO": {Severity: 6},
		"B_CRIT": {Severity: 2},
		"C_WARN": {Severity: 4},
		"D_CRIT": {Severity: 2},
	}
	tests := []struct {
		name        string
		ids         []string
		limit       int
		want        []string
		wantOmitted int
	}{
		{"under the limit is untouched", []string{"A_INFO", "B_CRIT"}, 3, []string{"A_INFO", "B_CRIT"}, 0},
		{"at the limit is untouched", []string{"A_INFO", "B_CRIT"}, 2, []string{"A_INFO", "B_CRIT"}, 0},
		{"over the limit keeps the most severe", []string{"A_INFO", "B_CRIT", "C_WARN", "D_CRIT"}, 3, []string{"B_CRIT", "D_CRIT", "C_WARN"}, 1},
		{"no sample ranks last", []string{"A_NOSAMPLE", "A_INFO", "B_CRIT"}, 2, []string{"B_CRIT", "A_INFO"}, 1},
		{"empty", nil, 2, nil, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, omitted := capNewMsgIDs(slices.Clone(tt.ids), samples, tt.limit)
			if !slices.Equal(got, tt.want) || omitted != tt.wantOmitted {
				t.Errorf("capNewMsgIDs() = %v, %d; want %v, %d", got, omitted, tt.want, tt.wantOmitted)
			}
		})
	}
}

// manyNewStore returns more new signatures than newMsgIDLimit, the last one
// with the only severe sample.
type manyNewStore struct{ stubStore }

func (s manyNewStore) GetNewMsgIDs(context.Context, model.AnalysisScope, time.Time, time.Time) ([]string, error) {
	ids := make([]string, 0, newMsgIDLimit+6)
	for i := range newMsgIDLimit + 5 {
		ids = append(ids, "NOISE_"+string(rune('A'+i)))
	}
	return append(ids, "ZZ_CHASSIS_ALARM"), nil
}

func (s manyNewStore) GetMsgIDSamples(_ context.Context, _ model.AnalysisScope, _ time.Time, keys []string, _ int) (map[string][]model.SampleMessage, error) {
	out := make(map[string][]model.SampleMessage, len(keys))
	for _, k := range keys {
		sev := 6
		if k == "ZZ_CHASSIS_ALARM" {
			sev = 1
		}
		out[k] = []model.SampleMessage{{Hostname: "edge1", Severity: sev, Message: k}}
	}
	return out, nil
}

// TestGatherCapsNewMsgIDs checks gather applies the cap and records what it
// cut, so the prompt can say how many signatures there were.
func TestGatherCapsNewMsgIDs(t *testing.T) {
	a := New(manyNewStore{}, ollama.New("http://unused", time.Second), Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	data, err := a.gather(context.Background(), model.AnalysisScope{Feed: feedNetlog}, 24*time.Hour, time.Now())
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	if len(data.NewMsgIDs) != newMsgIDLimit || data.NewMsgIDsOmitted != 6 {
		t.Fatalf("got %d shown, %d omitted; want %d, 6", len(data.NewMsgIDs), data.NewMsgIDsOmitted, newMsgIDLimit)
	}
	if data.NewMsgIDs[0] != "ZZ_CHASSIS_ALARM" {
		t.Errorf("first new signature = %q, want the alert-severity one", data.NewMsgIDs[0])
	}
}

// untilStore records the end of the window each run queries.
type untilStore struct {
	stubStore
	until *time.Time
}

func (s untilStore) GetTopMsgIDs(_ context.Context, scope model.AnalysisScope, _ time.Time, _ int) ([]model.MsgIDCount, error) {
	*s.until = scope.Until
	return nil, nil
}

// TestRunReadsTheRequestedWindow runs a report whose window ended hours ago,
// as one that waited in the queue does.
func TestRunReadsTheRequestedWindow(t *testing.T) {
	srv := newFakeOllamaServer()
	defer srv.Close()
	end := time.Now().UTC().Add(-5 * time.Hour).Truncate(time.Minute)
	var until time.Time
	a := New(untilStore{until: &until}, ollama.New(srv.srv.URL, 5*time.Second), Config{Model: "test"}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	res, err := a.Run(t.Context(), RunParams{Feed: feedSrvlog, Period: time.Hour, PeriodEnd: end, Mode: modeDaily})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !until.Equal(end) || !res.PeriodEnd.Equal(end) || !res.PeriodStart.Equal(end.Add(-time.Hour)) {
		t.Errorf("queried until %v, reported %v to %v; want the hour up to %v", until, res.PeriodStart, res.PeriodEnd, end)
	}
}

// TestSparklinesShowQuietBuckets leaves a hole in the rows and expects it as
// empty cells, not as two neighbouring bars.
func TestSparklinesShowQuietBuckets(t *testing.T) {
	since := time.Date(2026, 6, 17, 6, 20, 0, 0, time.UTC)
	rows := []model.AnalysisVolumeBucket{
		{Bucket: since.Truncate(time.Hour), Total: 8, ErrorCount: 8},
		{Bucket: since.Truncate(time.Hour).Add(4 * time.Hour), Total: 8},
	}
	total, errs := sparklines(rows, since, since.Add(5*time.Hour), 60)
	if want := "█   █ "; total != want {
		t.Errorf("total = %q, want %q", total, want)
	}
	if want := "█     "; errs != want {
		t.Errorf("errors = %q, want %q", errs, want)
	}
	if total, errs := sparklines(nil, since, since.Add(time.Hour), 60); total != "" || errs != "" {
		t.Errorf("no rows = %q, %q; want neither, so an empty window stays empty", total, errs)
	}
}
