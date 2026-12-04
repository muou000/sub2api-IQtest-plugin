package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"local.sub2api/iqtest/internal/modeltrace"
)

func TestScheduledProbesAndDisplay(t *testing.T) {
	const key = "sk-example-scheduler-test"
	text := strings.TrimSuffix(strings.Repeat("32,17,79,201,5,355,51,2,124,258,", 34), ",")
	prediction, err := modeltrace.ModelTracePredict(text, 332)
	if err != nil {
		t.Fatal(err)
	}
	const rejectedModel = "gpt-6-astra"
	var calls atomic.Int32
	started := make(chan string, 8)
	unblock := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "POST" || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("X-Forwarded-For") != "" {
			t.Error("gateway request method, path or headers differ")
		}
		var payload struct {
			Model  string
			Stream bool
			Store  *bool
			Input  []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || !payload.Stream || payload.Store == nil || *payload.Store || len(payload.Input) != 1 || payload.Input[0].Role != "user" || !strings.Contains(payload.Input[0].Content, "355") {
			t.Error("unexpected challenge body")
		}
		started <- payload.Model
		select {
		case <-unblock:
		case <-r.Context().Done():
			return
		}
		if payload.Model == rejectedModel {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, key)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\ndata: {\"type\":\"response.completed\"}\n\n", text)
	}))
	defer upstream.Close()
	path := filepath.Join(t.TempDir(), "history.json")
	store, err := openHistory(path, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config{apiKey: key, models: []string{"gpt-5.4", rejectedModel}, interval: 100 * time.Millisecond, window: time.Hour}
	runner := newScheduler(cfg, newGateway(upstream.URL+"/v1/responses", 4*time.Second), store, time.Now())
	app := &application{runner: runner}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runner.loop(ctx)
	}()
	defer func() { cancel(); <-done }()

	deadline := time.After(3 * time.Second)
	for range cfg.models {
		select {
		case <-started:
		case <-deadline:
			t.Fatal("scheduled models did not start in parallel")
		}
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, pagePath+"api/history", nil)
	app.ServeHTTP(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"running":true`) || strings.Contains(w.Body.String(), key) {
		t.Fatal("history endpoint did not show the in-progress scheduled round safely")
	}
	if calls.Load() != 2 {
		t.Fatal("viewing the page triggered a probe")
	}
	close(unblock)

	waitUntil(t, func() bool { return runner.snapshot(1).TotalRuns >= 2 })
	cancel()
	<-done
	w = httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, pagePath+"api/history", nil))
	var snapshot historySnapshot
	if err := json.Unmarshal(w.Body.Bytes(), &snapshot); err != nil || snapshot.TotalRuns < 2 || strings.Contains(w.Body.String(), key) {
		t.Fatalf("unexpected history response: %v", err)
	}
	last := snapshot.Records[0]
	previous := snapshot.Records[1]
	if last.StartedAt.Sub(previous.CompletedAt) < cfg.interval {
		t.Errorf("interval was not measured from the preceding completed round")
	}
	wantFirst := "mismatch"
	if !prediction.Accepted {
		wantFirst = "inconclusive"
	} else if prediction.Model == cfg.models[0] {
		wantFirst = "match"
	}
	if len(last.Results) != 2 || last.Results[0].Model != cfg.models[0] || last.Results[0].Status != wantFirst || last.Results[1].Model != rejectedModel || last.Results[1].Status != "error" {
		t.Errorf("unexpected results: %#v", last.Results)
	}
	reloaded, err := openHistory(path, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, count := reloaded.page(time.Now().Add(-time.Hour), 1); count != snapshot.TotalRuns {
		t.Fatalf("restart loaded %d records, want %d", count, snapshot.TotalRuns)
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), key) {
		t.Fatal("history file read failed or contains the API key")
	}
}

func TestHistoryWindowAndPagination(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.json")
	now := time.Now().UTC()
	cutoff := now.Add(-time.Hour)
	store, err := openHistory(path, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	for i := historyPageSize + 2; i >= 0; i-- {
		completed := now.Add(-time.Duration(i) * time.Minute)
		if err := store.add(runRecord{StartedAt: completed.Add(-time.Second), CompletedAt: completed}, cutoff); err != nil {
			t.Fatal(err)
		}
	}
	records, page, total := store.page(cutoff, 50)
	if page != 2 || len(records) != 3 || total != historyPageSize+3 || !records[0].CompletedAt.Equal(now.Add(-time.Duration(historyPageSize)*time.Minute)) {
		t.Fatalf("invalid last page: %d (%d records of %d)", page, len(records), total)
	}
	pruned, err := openHistory(path, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, total := pruned.page(cutoff, 1); total != 0 || !pruned.latestCompleted().Equal(now) {
		t.Fatal("expired records were retained or last completion metadata was lost")
	}
	cfg := config{models: []string{"gpt-5.4"}, interval: 30 * time.Minute, window: time.Hour}
	resumed := newScheduler(cfg, nil, pruned, now.Add(time.Second)).snapshot(1)
	if resumed.NextRunAt == nil || !resumed.NextRunAt.Equal(now.Add(cfg.interval)) {
		t.Fatal("restart did not resume the schedule after pruning")
	}
}

func TestGroupHistoryFiltersBeforePaging(t *testing.T) {
	store, err := openHistory(filepath.Join(t.TempDir(), "group-history.json"), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	rows := []runRecord{
		{CompletedAt: now.Add(-2 * time.Minute), Results: []checkResult{{Model: "legacy"}}},
		{CompletedAt: now.Add(-time.Minute), Groups: []groupRun{{GroupID: 8, GroupName: "分组 #8"}, {GroupID: 9, GroupName: "分组 #9"}}},
		{CompletedAt: now, Groups: []groupRun{{GroupID: 9, GroupName: "分组 #9"}}},
	}
	for _, row := range rows {
		if err := store.add(row, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config{models: []string{"gpt-6-sol"}, interval: time.Hour, window: time.Hour}
	app := &application{runner: newScheduler(cfg, nil, store, now)}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, pagePath+"api/history?group=8", nil))
	var snapshot historySnapshot
	if err := json.Unmarshal(w.Body.Bytes(), &snapshot); err != nil || snapshot.Group != "8" || snapshot.TotalRuns != 1 ||
		len(snapshot.Records) != 1 || len(snapshot.Records[0].Groups) != 1 || snapshot.Records[0].Groups[0].GroupID != 8 {
		t.Fatalf("unexpected filtered snapshot: %s", w.Body.String())
	}
	all := app.runner.snapshot(1)
	if all.TotalRuns != 3 || len(all.Records[2].Results) != 1 || all.Records[2].Results[0].Model != "legacy" {
		t.Fatal("unfiltered history must preserve legacy records")
	}
}

func TestHistoryRejectsUnrelatedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unrelated.json")
	const original = `{"other_service":"example"}`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openHistory(path, time.Now()); err == nil {
		t.Fatal("expected invalid history to be rejected")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != original {
		t.Fatal("invalid history file was modified")
	}
}

func TestReadOnlyRoutesAndCleanMenuURL(t *testing.T) {
	app := &application{}
	for _, test := range []struct {
		method, path string
		status       int
	}{
		{http.MethodPost, pagePath + "api/check", http.StatusMethodNotAllowed},
		{http.MethodPost, pagePath + "api/history", http.StatusMethodNotAllowed},
		{http.MethodGet, pagePath + "api/check", http.StatusNotFound},
		{http.MethodGet, pagePath + "api/config", http.StatusNotFound},
		{http.MethodGet, pagePath + "api/history?page=-1", http.StatusBadRequest},
		{http.MethodGet, pagePath + "?token=fake-session-token&ui_mode=embedded", http.StatusSeeOther},
	} {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest(test.method, test.path, nil))
		if w.Code != test.status {
			t.Errorf("%s %s status = %d, want %d", test.method, test.path, w.Code, test.status)
		}
		if test.status == http.StatusSeeOther && (w.Header().Get("Location") != pagePath || w.Header().Get("Referrer-Policy") != "no-referrer") {
			t.Errorf("menu launch parameters were not cleared: %s", w.Header().Get("Location"))
		}
	}
}

func TestConfigValidation(t *testing.T) {
	env := map[string]string{
		"IQTEST_SUB2API_URL": "http://localhost:8080/v1/",
		"IQTEST_API_KEY":     "example-test-key",
		"IQTEST_MODELS":      "gpt-5.4, gpt-5.5, gpt-5.4",
	}
	readEnv := func(name string) string { return env[name] }
	cfg, err := loadConfig(readEnv)
	if err != nil || cfg.endpoint != "http://localhost:8080/v1/responses" || cfg.interval != 30*time.Minute || cfg.window != 168*time.Hour || len(cfg.models) != 2 {
		t.Fatalf("expected valid config with defaults and deduplicated models: %v", err)
	}
	env["IQTEST_INTERVAL"] = "-1m"
	if _, err := loadConfig(readEnv); err == nil || !strings.Contains(err.Error(), "IQTEST_INTERVAL") {
		t.Error("negative interval was accepted")
	}
	env["IQTEST_API_KEY"] = "invalid test key"
	if _, err := loadConfig(readEnv); err == nil || strings.Contains(err.Error(), env["IQTEST_API_KEY"]) {
		t.Error("invalid credential should be rejected without echoing its value")
	}
}

func TestResponseFormats(t *testing.T) {
	const delta = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"1, 2, 3\"}\n\n"
	for _, test := range []struct {
		name, media, body, text string
		unusable                bool
	}{
		{"JSON completed", "application/json", `{"status":"completed","output":[{"content":[{"type":"output_text","text":"1, 2, 3"}]}]}`, "1, 2, 3", false},
		{"SSE completed", "text/event-stream", delta + "event: response.completed\r\ndata: {\r\ndata: \"response\": {\"status\":\"completed\"}}\r\n\r\n", "1, 2, 3", false},
		{"SSE without Content-Type", "", ": keepalive\n\n" + delta + `data: {"type":"response.completed"}`, "1, 2, 3", false},
		{"SSE concatenated JSON", "text/event-stream", "data: {\"type\":\"ignored\",\"delta\":{},\"response\":42}{\"type\":\"response.output_text.delta\",\"delta\":\"1, 2, 3\"}{\"type\":\"response.completed\"}\n\n", "1, 2, 3", false},
		{"SSE without blank separators", "application/octet-stream", "data: {\"type\":\"response.output_text.delta\",\"delta\":\"1, 2, 3\"}\ndata: {\"type\":\"response.completed\"}\ndata: [DONE]\n", "1, 2, 3", false},
		{"SSE malformed frame", "text/event-stream", `data: {"type":"response.completed"}{`, "", true},
		{"SSE truncation", "text/event-stream", delta + "data: {\"type\":\"response.output_text.done\"}\n\n", "", true},
		{"SSE failed", "text/event-stream", delta + "data: {\"type\":\"response.failed\"}\n\ndata: [DONE]\n\n", "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			w.Header().Set("Content-Type", test.media)
			fmt.Fprint(w, test.body)
			resp := w.Result()
			defer resp.Body.Close()
			got, _, err := readResponses(resp)
			if (err != nil) != test.unusable || got != test.text {
				t.Errorf("text = %q, err = %v", got, err)
			}
		})
	}
}

func TestProbeLogKeepsAllowlistedFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "iqtest-history.json.log")
	record := runRecord{Groups: []groupRun{{GroupID: 4, Results: []checkResult{{
		Model: "gpt-6.2-sol", Status: "error", ElapsedMS: 43, Error: "raw-secret", Note: "raw-secret",
		diagnostic: probeDiagnostic{Code: "invalid_sse", HTTPStatus: 200, Format: "sse"},
	}}}}}
	if err := writeProbeLog(path, record); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(content), `"http_status":200`) || !strings.Contains(string(content), `"code":"invalid_sse"`) || strings.Contains(string(content), "raw-secret") {
		t.Fatal("probe log did not preserve safe metadata")
	}
}

func waitUntil(t *testing.T, condition func() bool) {
	t.Helper()
	end := time.Now().Add(30 * time.Second)
	for time.Now().Before(end) {
		if condition() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for scheduled rounds")
}
