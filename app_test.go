package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"local.sub2api/iqtest/internal/modeltrace"
)

func TestCheckThroughMockGateway(t *testing.T) {
	const key = "sk-example-test"
	// This synthetic response is only for testing request/response plumbing.
	text := strings.TrimSuffix(strings.Repeat("32,17,79,201,5,355,51,2,124,258,", 34), ",")
	prediction, err := modeltrace.ModelTracePredict(text, 332)
	if err != nil {
		t.Fatal(err)
	}
	theOtherModel := "gpt-5.4"
	if theOtherModel == prediction.Model {
		theOtherModel = "gpt-5.5"
	}
	models := []string{prediction.Model, theOtherModel, "gpt-5.6-sol"}
	if models[2] == prediction.Model {
		models[2] = "gpt-6-astra"
	}
	started := make(chan struct{}, len(models))
	unblock := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("X-Forwarded-For") != "203.0.113.1" || r.Header.Get("Cookie") != "" {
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
		started <- struct{}{}
		select {
		case <-unblock:
		case <-r.Context().Done():
			return
		}
		if payload.Model == models[2] {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, key) // Ensure raw gateway content stays out of the response.
			return
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\ndata: {\"type\":\"response.completed\"}\n\n", text)
	}))
	defer upstream.Close()
	app := newApplication(models, newGateway(upstream.URL+"/v1/responses", 4*time.Second))
	app.trustedProxy = netip.MustParseAddr("192.0.2.1")
	body, _ := json.Marshal(map[string][]string{"models": models})
	makeRequest := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, pagePath+"api/check", strings.NewReader(string(body)))
		r.RemoteAddr = "192.0.2.1:30100"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("X-IQTest-Client-IP", "203.0.113.1")
		r.Header.Set("X-Forwarded-For", "198.51.100.99")
		r.Header.Set("Cookie", "session=example")
		return r
	}
	resultHTTP := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, makeRequest())
		resultHTTP <- w
	}()
	deadline := time.After(3 * time.Second)
	for range models {
		select {
		case <-started:
		case <-deadline:
			close(unblock)
			t.Fatal("selected models did not start in parallel")
		}
	}
	concurrent := httptest.NewRecorder()
	app.ServeHTTP(concurrent, makeRequest())
	close(unblock)
	if concurrent.Code != http.StatusTooManyRequests {
		t.Errorf("concurrent request for same key returned %d", concurrent.Code)
	}
	w := <-resultHTTP
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), key) {
		t.Fatalf("unexpected check response status or credential exposure, status %d", w.Code)
	}
	var bodyResult struct{ Results []checkResult }
	if err := json.Unmarshal(w.Body.Bytes(), &bodyResult); err != nil || len(bodyResult.Results) != len(models) {
		t.Fatalf("unexpected result shape: %v", err)
	}
	want := []string{"match", "mismatch", "error"}
	if prediction.Probability < minConfidence {
		want[0], want[1] = "inconclusive", "inconclusive"
	}
	for i, res := range bodyResult.Results {
		if res.Model != models[i] || res.Status != want[i] {
			t.Errorf("result %d = %+v, want %s %s", i, res, models[i], want[i])
		}
	}
}

func TestRequestValidation(t *testing.T) {
	app := newApplication([]string{"gpt-5.4"}, nil)
	for _, tt := range []struct {
		name, auth, body, site string
		want                   int
	}{
		{"missing key", "", `{"models":["gpt-5.4"]}`, "", http.StatusUnauthorized},
		{"origin", "Bearer fake", `{"models":["gpt-5.4"]}`, "cross-site", http.StatusForbidden},
		{"arbitrary gateway", "Bearer fake", `{"models":["gpt-5.4"],"url":"https://example.com"}`, "", http.StatusBadRequest},
		{"unknown model", "Bearer fake", `{"models":["gpt-6-astra"]}`, "", http.StatusBadRequest},
		{"duplicate model", "Bearer fake", `{"models":["gpt-5.4","gpt-5.4"]}`, "", http.StatusBadRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, pagePath+"api/check", strings.NewReader(tt.body))
			r.Header.Set("Authorization", tt.auth)
			r.Header.Set("Sec-Fetch-Site", tt.site)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			app.ServeHTTP(w, r)
			if w.Code != tt.want {
				t.Errorf("HTTP %d, want %d", w.Code, tt.want)
			}
		})
	}
}

func TestResponseFormats(t *testing.T) {
	const delta = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"1, 2, 3\"}\n\n"
	for _, tt := range []struct {
		name, media, body, text string
		unusable                bool
	}{
		{"JSON completed", "application/json", `{"status":"completed","output":[{"content":[{"type":"output_text","text":"1, 2, 3"}]}]}`, "1, 2, 3", false},
		{"SSE completed", "text/event-stream", delta + "event: response.completed\r\ndata: {\r\ndata: \"response\": {\"status\":\"completed\"}}\r\n\r\n", "1, 2, 3", false},
		{"SSE truncation", "text/event-stream", delta + "data: {\"type\":\"response.output_text.done\"}\n\n", "", true},
		{"SSE failed", "text/event-stream", delta + "data: {\"type\":\"response.failed\"}\n\ndata: [DONE]\n\n", "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			w.Header().Set("Content-Type", tt.media)
			fmt.Fprint(w, tt.body)
			resp := w.Result()
			defer resp.Body.Close()
			got, err := responseText(resp)
			if (err != nil) != tt.unusable || got != tt.text {
				t.Errorf("text = %q, err = %v", got, err)
			}
		})
	}
}
