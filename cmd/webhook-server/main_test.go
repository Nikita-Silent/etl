package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/user/go-frontol-loader/pkg/auth"
	"github.com/user/go-frontol-loader/pkg/models"
	"github.com/user/go-frontol-loader/pkg/pipeline"
)

func newTestServer(t *testing.T, token string) *Server {
	t.Helper()

	cfg := &models.Config{
		DBHost:             "invalid",
		DBPort:             5432,
		DBUser:             "user",
		DBPassword:         "pass",
		DBName:             "db",
		DBSSLMode:          "disable",
		FTPHost:            "invalid",
		FTPPort:            21,
		FTPUser:            "user",
		FTPPassword:        "pass",
		FTPRequestDir:      "/request",
		FTPResponseDir:     "/response",
		ServerPort:         8080,
		WebhookBearerToken: token,
	}

	s := NewServer(cfg)
	// Prevent worker start in tests by marking queues active.
	loadQueue := s.queueManager.GetOrCreateQueue(OperationTypeLoad)
	loadQueue.workerStarted = true
	downloadQueue := s.queueManager.GetOrCreateQueue(OperationTypeDownload)
	downloadQueue.workerStarted = true

	return s
}

func newTestMux(s *Server) *http.ServeMux {
	mux := http.NewServeMux()
	bearerAuth := auth.BearerAuthMiddleware(s.logger.Logger, s.config.WebhookBearerToken)

	mux.HandleFunc("/api/load", bearerAuth(s.webhookHandler))
	mux.HandleFunc("/api/files", bearerAuth(s.downloadHandler))
	mux.HandleFunc("/api/queue/status", bearerAuth(s.queueStatusHandler))
	mux.HandleFunc("/api/kassas", bearerAuth(s.listKassasHandler))
	mux.HandleFunc("/api/health", s.healthHandler)
	mux.HandleFunc("/api/docs", s.docsHandler)
	mux.HandleFunc("/api/openapi.yaml", s.openAPIHandler)

	return mux
}

func findRepoRoot(t *testing.T) string {
	t.Helper()

	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}

	dir := wd
	for range 6 {
		if _, err := os.Stat(filepath.Join(dir, "api", "openapi.yaml")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}

	t.Fatalf("repo root not found from %s", wd)
	return ""
}

func TestWebhookHandler_RequiresAuth(t *testing.T) {
	s := newTestServer(t, "token")
	mux := newTestMux(s)

	req := httptest.NewRequest(http.MethodPost, "/api/load", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestWebhookHandler_InvalidJSON(t *testing.T) {
	s := newTestServer(t, "token")
	mux := newTestMux(s)

	req := httptest.NewRequest(http.MethodPost, "/api/load", strings.NewReader(`{`))
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
}

func TestWebhookHandler_BodyTooLarge(t *testing.T) {
	s := newTestServer(t, "token")
	mux := newTestMux(s)

	body := `{"date":"2024-01-01","pad":"` + strings.Repeat("x", maxLoadRequestBodyBytes) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/load", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d", rec.Code)
	}
	if size := s.queueManager.GetOrCreateQueue(OperationTypeLoad).Size(); size != 0 {
		t.Fatalf("expected nothing enqueued, got %d", size)
	}
}

func TestWebhookHandler_InvalidDate(t *testing.T) {
	s := newTestServer(t, "token")
	mux := newTestMux(s)

	req := httptest.NewRequest(http.MethodPost, "/api/load", strings.NewReader(`{"date":"2024-13-01"}`))
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
}

func TestWebhookHandler_Queued(t *testing.T) {
	s := newTestServer(t, "token")
	mux := newTestMux(s)

	req := httptest.NewRequest(http.MethodPost, "/api/load", strings.NewReader(`{"date":"2024-12-01"}`))
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", rec.Code)
	}

	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["status"] != "queued" {
		t.Fatalf("expected status queued, got %v", payload["status"])
	}
	if payload["request_id"] == "" {
		t.Fatalf("expected request_id to be set")
	}
	if got := rec.Header().Get("X-Operation-ID"); got == "" {
		t.Fatal("expected X-Operation-ID header to be set")
	}
}

func TestWebhookHandler_MethodNotAllowed(t *testing.T) {
	s := newTestServer(t, "")
	req := httptest.NewRequest(http.MethodGet, "/api/load", nil)
	rec := httptest.NewRecorder()
	s.webhookHandler(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rec.Code)
	}
}

func TestDownloadHandler_MissingParams(t *testing.T) {
	s := newTestServer(t, "token")
	mux := newTestMux(s)

	req := httptest.NewRequest(http.MethodGet, "/api/files", nil)
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
}

func TestQueueStatusHandler_OK(t *testing.T) {
	s := newTestServer(t, "token")
	mux := newTestMux(s)

	req := httptest.NewRequest(http.MethodGet, "/api/queue/status", nil)
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if shuttingDown, ok := payload["is_shutting_down"].(bool); !ok || shuttingDown {
		t.Fatalf("expected is_shutting_down=false, got %v", payload["is_shutting_down"])
	}
}

func TestDocsHandler_OK(t *testing.T) {
	root := findRepoRoot(t)
	specPath := filepath.Join(root, "api", "openapi.yaml")
	specBytes, err := os.ReadFile(specPath)
	if err != nil {
		t.Fatalf("read openapi spec: %v", err)
	}

	originalSpec := openAPISpec
	openAPISpec = specBytes
	t.Cleanup(func() {
		openAPISpec = originalSpec
	})

	s := newTestServer(t, "")
	req := httptest.NewRequest(http.MethodGet, "/api/docs", nil)
	rec := httptest.NewRecorder()
	s.docsHandler(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("expected text/html content type, got %s", rec.Header().Get("Content-Type"))
	}
}

func TestOpenAPIHandler_OK(t *testing.T) {
	root := findRepoRoot(t)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatalf("chdir to repo root: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(wd)
	})

	s := newTestServer(t, "")
	req := httptest.NewRequest(http.MethodGet, "/api/openapi.yaml", nil)
	rec := httptest.NewRecorder()
	s.openAPIHandler(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "application/yaml") {
		t.Fatalf("expected yaml content type, got %s", rec.Header().Get("Content-Type"))
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("openapi:")) {
		t.Fatalf("expected openapi spec in response")
	}
}

func TestHealthHandler_MethodNotAllowed(t *testing.T) {
	s := newTestServer(t, "")
	req := httptest.NewRequest(http.MethodPost, "/api/health", nil)
	rec := httptest.NewRecorder()
	s.healthHandler(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rec.Code)
	}
}

func TestListKassas_MethodNotAllowed(t *testing.T) {
	s := newTestServer(t, "")
	req := httptest.NewRequest(http.MethodPost, "/api/kassas", nil)
	rec := httptest.NewRecorder()
	s.listKassasHandler(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rec.Code)
	}
}

func TestDownloadHandler_MethodNotAllowed(t *testing.T) {
	s := newTestServer(t, "")
	req := httptest.NewRequest(http.MethodPost, "/api/files", nil)
	rec := httptest.NewRecorder()
	s.downloadHandler(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rec.Code)
	}
}

func TestDownloadHandler_SynchronousFailure(t *testing.T) {
	s := newTestServer(t, "token")
	mux := newTestMux(s)

	req := httptest.NewRequest(http.MethodGet, "/api/files?source_folder=P13&date=2024-12-01", nil)
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", rec.Code)
	}
	if s.queueManager.GetQueueSize(OperationTypeDownload) != 0 {
		t.Fatalf("expected download queue size 0, got %d", s.queueManager.GetQueueSize(OperationTypeDownload))
	}
}

func TestEnqueueRejectedDuringShutdown(t *testing.T) {
	s := newTestServer(t, "")
	s.stopping.Store(true)

	err := s.enqueue(&QueueItem{
		RequestID:     "req-test",
		Date:          "2024-12-01",
		OperationType: OperationTypeLoad,
		Logger:        s.logger,
		CreatedAt:     time.Now(),
	})
	if err == nil {
		t.Fatal("enqueue() expected shutdown error, got nil")
	}
}

func TestQueueStatusHandler_ShuttingDownFlag(t *testing.T) {
	s := newTestServer(t, "token")
	s.stopping.Store(true)
	mux := newTestMux(s)

	req := httptest.NewRequest(http.MethodGet, "/api/queue/status", nil)
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if shuttingDown, ok := payload["is_shutting_down"].(bool); !ok || !shuttingDown {
		t.Fatalf("expected is_shutting_down=true, got %v", payload["is_shutting_down"])
	}
}

func TestStopDrainsLoadQueue(t *testing.T) {
	s := NewServer(&models.Config{
		DBHost:             "invalid",
		DBPort:             5432,
		DBUser:             "user",
		DBPassword:         "pass",
		DBName:             "db",
		DBSSLMode:          "disable",
		FTPHost:            "invalid",
		FTPPort:            21,
		FTPUser:            "user",
		FTPPassword:        "pass",
		FTPRequestDir:      "/request",
		FTPResponseDir:     "/response",
		ServerPort:         8080,
		ShutdownTimeout:    time.Second,
		WaitDelayMinutes:   time.Millisecond,
		WebhookBearerToken: "token",
	})

	queue := s.queueManager.GetOrCreateQueue(OperationTypeLoad)
	queue.workerStarted = false

	for range 2 {
		if err := s.enqueue(&QueueItem{
			RequestID:     "req-stop-" + time.Now().Format("150405.000000000"),
			Date:          "2024-12-01",
			OperationType: OperationTypeLoad,
			Logger:        s.logger,
			CreatedAt:     time.Now(),
		}); err != nil {
			t.Fatalf("enqueue() unexpected error: %v", err)
		}
	}

	completed := make(chan struct{})
	go func() {
		s.Stop()
		close(completed)
	}()

	select {
	case <-completed:
	case <-time.After(3 * time.Second):
		t.Fatal("Stop() timed out waiting for queue drain")
	}

	if got := s.queueManager.GetQueueSize(OperationTypeLoad); got != 0 {
		t.Fatalf("expected load queue to drain, got %d items", got)
	}
}

func TestRunETLPipelineTimeoutDoesNotReleaseQueueEarly(t *testing.T) {
	s := newTestServer(t, "")
	s.config.WebhookTimeoutMinutes = 1
	s.config.WebhookReportResultWaitTimeout = 20 * time.Millisecond

	oldRunPipeline := runPipelineFunc
	oldTimeoutDuration := webhookTimeoutDurationFunc
	defer func() {
		runPipelineFunc = oldRunPipeline
		webhookTimeoutDurationFunc = oldTimeoutDuration
	}()

	pipelineStarted := make(chan struct{}, 1)
	allowFinish := make(chan struct{})
	runPipelineFunc = func(ctx context.Context, logger *slog.Logger, cfg *models.Config, date string) (*pipeline.PipelineResult, error) {
		pipelineStarted <- struct{}{}
		<-allowFinish
		return &pipeline.PipelineResult{Status: pipeline.PipelineStatusCompleted, Success: true}, nil
	}
	webhookTimeoutDurationFunc = func(minutes int) time.Duration {
		return 10 * time.Millisecond
	}

	done := make(chan struct{})
	go func() {
		s.runETLPipeline(context.Background(), "op-timeout", "req-timeout", "2026-03-23", TriggerAPI, s.logger)
		close(done)
	}()

	select {
	case <-pipelineStarted:
	case <-time.After(time.Second):
		t.Fatal("pipeline did not start")
	}

	time.Sleep(40 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("runETLPipeline returned before pipeline completion")
	default:
	}

	close(allowFinish)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("runETLPipeline did not return after pipeline completion")
	}
}

func TestRunETLPipelineSendsFinalReportAfterTimeout(t *testing.T) {
	var (
		mu       sync.Mutex
		statuses []string
	)
	reportServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { _ = r.Body.Close() }()
		var report WebhookReport
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
			t.Fatalf("decode report: %v", err)
		}
		mu.Lock()
		statuses = append(statuses, report.Status)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer reportServer.Close()

	s := newTestServer(t, "")
	s.config.WebhookTimeoutMinutes = 1
	s.config.WebhookReportURL = reportServer.URL
	s.config.WebhookReportResultWaitTimeout = 100 * time.Millisecond

	oldRunPipeline := runPipelineFunc
	oldTimeoutDuration := webhookTimeoutDurationFunc
	defer func() {
		runPipelineFunc = oldRunPipeline
		webhookTimeoutDurationFunc = oldTimeoutDuration
	}()

	pipelineStarted := make(chan struct{}, 1)
	allowFinish := make(chan struct{})
	runPipelineFunc = func(ctx context.Context, logger *slog.Logger, cfg *models.Config, date string) (*pipeline.PipelineResult, error) {
		pipelineStarted <- struct{}{}
		<-allowFinish
		return &pipeline.PipelineResult{Status: pipeline.PipelineStatusCompleted, Success: true}, nil
	}
	webhookTimeoutDurationFunc = func(minutes int) time.Duration {
		return 10 * time.Millisecond
	}

	done := make(chan struct{})
	go func() {
		s.runETLPipeline(context.Background(), "op-timeout-final", "req-timeout-final", "2026-03-23", TriggerAPI, s.logger)
		close(done)
	}()

	select {
	case <-pipelineStarted:
	case <-time.After(time.Second):
		t.Fatal("pipeline did not start")
	}

	time.Sleep(30 * time.Millisecond)
	close(allowFinish)

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("runETLPipeline did not finish")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(statuses) != 2 {
		t.Fatalf("report count = %d, want 2 (%v)", len(statuses), statuses)
	}
	if statuses[0] != "timeout" {
		t.Fatalf("first report status = %q, want timeout", statuses[0])
	}
	if statuses[1] != string(pipeline.PipelineStatusCompleted) {
		t.Fatalf("second report status = %q, want %q", statuses[1], pipeline.PipelineStatusCompleted)
	}
}

func TestGetTotalSizeCountsQueuedItems(t *testing.T) {
	rqm := NewRequestQueueManager(10)
	loadQueue := rqm.GetOrCreateQueue(OperationTypeLoad)
	downloadQueue := rqm.GetOrCreateQueue(OperationTypeDownload)

	if err := loadQueue.Enqueue(&QueueItem{RequestID: "1"}); err != nil {
		t.Fatalf("enqueue load 1: %v", err)
	}
	if err := loadQueue.Enqueue(&QueueItem{RequestID: "2"}); err != nil {
		t.Fatalf("enqueue load 2: %v", err)
	}
	if err := downloadQueue.Enqueue(&QueueItem{RequestID: "3"}); err != nil {
		t.Fatalf("enqueue download: %v", err)
	}

	if got := rqm.GetTotalSize(); got != 3 {
		t.Fatalf("GetTotalSize() = %d, want 3", got)
	}
}

func TestQueueStatusHandler_MethodNotAllowed(t *testing.T) {
	s := newTestServer(t, "")
	req := httptest.NewRequest(http.MethodPost, "/api/queue/status", nil)
	rec := httptest.NewRecorder()
	s.queueStatusHandler(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rec.Code)
	}
}

func TestDocsHandler_MethodNotAllowed(t *testing.T) {
	s := newTestServer(t, "")
	req := httptest.NewRequest(http.MethodPost, "/api/docs", nil)
	rec := httptest.NewRecorder()
	s.docsHandler(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rec.Code)
	}
}

func TestOpenAPIHandler_MethodNotAllowed(t *testing.T) {
	s := newTestServer(t, "")
	req := httptest.NewRequest(http.MethodPost, "/api/openapi.yaml", nil)
	rec := httptest.NewRecorder()
	s.openAPIHandler(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rec.Code)
	}
}

func TestWebhookHandler_DefaultDate(t *testing.T) {
	s := newTestServer(t, "token")
	mux := newTestMux(s)

	req := httptest.NewRequest(http.MethodPost, "/api/load", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", rec.Code)
	}

	var payload struct {
		Date string `json:"date"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if want := time.Now().AddDate(0, 0, -1).Format("2006-01-02"); payload.Date != want {
		t.Fatalf("default date = %q, want yesterday %q", payload.Date, want)
	}
}

func TestWebhookHandler_RejectsToday(t *testing.T) {
	s := newTestServer(t, "token")
	mux := newTestMux(s)

	req := httptest.NewRequest(http.MethodPost, "/api/load", strings.NewReader(`{"date":"`+time.Now().Format("2006-01-02")+`"}`))
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for today, got %d", rec.Code)
	}
}

func TestCheckAuthConfig(t *testing.T) {
	cases := []struct {
		name    string
		cfg     models.Config
		wantErr bool
	}{
		{name: "token configured", cfg: models.Config{WebhookBearerToken: "secret"}},
		{name: "explicitly disabled", cfg: models.Config{WebhookAuthDisabled: true}},
		{name: "empty token without opt-out", cfg: models.Config{}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := checkAuthConfig(&tc.cfg)
			if (err != nil) != tc.wantErr {
				t.Fatalf("checkAuthConfig() err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestLoadStale(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	ago := func(h int) *time.Time { t := now.Add(-time.Duration(h) * time.Hour); return &t }
	for _, tc := range []struct {
		name    string
		started time.Time
		last    *time.Time
		want    bool
	}{
		{name: "completed 25h ago", started: *ago(100), last: ago(25), want: false},
		{name: "completed 27h ago", started: *ago(100), last: ago(27), want: true},
		{name: "fresh process, empty history", started: *ago(1), want: false},
		{name: "old process, empty history", started: *ago(27), want: true},
		{name: "fresh process, old load", started: *ago(1), last: ago(200), want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := loadStale(now, tc.started, tc.last); got != tc.want {
				t.Fatalf("loadStale() = %v, want %v", got, tc.want)
			}
		})
	}
}

// Ошибка проверки свежести даёт 503 и статус unknown, текст ошибки наружу не уходит.
func TestHealthHandler_LastLoadCheckErrorIsUnknownWithoutDetails(t *testing.T) {
	s := newTestServer(t, "")
	orig := lastCompletedLoadFunc
	lastCompletedLoadFunc = func(ctx context.Context, s *Server) (*time.Time, error) {
		return nil, errors.New(`permission denied for table etl_operation_runs host=secret-db`)
	}
	t.Cleanup(func() { lastCompletedLoadFunc = orig })

	rec := httptest.NewRecorder()
	s.healthHandler(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"last_load":{"status":"unknown"}`) || strings.Contains(body, "secret-db") || strings.Contains(body, "etl_operation_runs") {
		t.Fatalf("body = %s, want last_load unknown without error text", body)
	}
}

// Зависший запрос свежести (БД недоступна по сети) обрывается по таймауту и даёт unknown.
func TestHealthHandler_LastLoadCheckHangsIsUnknown(t *testing.T) {
	s := newTestServer(t, "")
	origFn, origTimeout := lastCompletedLoadFunc, lastLoadCheckTimeout
	lastLoadCheckTimeout = 50 * time.Millisecond
	lastCompletedLoadFunc = func(ctx context.Context, s *Server) (*time.Time, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	t.Cleanup(func() { lastCompletedLoadFunc, lastLoadCheckTimeout = origFn, origTimeout })

	rec := httptest.NewRecorder()
	s.healthHandler(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))

	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"last_load":{"status":"unknown"}`) {
		t.Fatalf("status = %d, body = %s, want 503 with last_load unknown", rec.Code, rec.Body.String())
	}
}
