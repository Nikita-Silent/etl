package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"
	_ "time/tzdata" // TZ работает и в образе без системной базы часовых поясов

	"github.com/user/go-frontol-loader/pkg/config"
	"github.com/user/go-frontol-loader/pkg/logger"
	"github.com/user/go-frontol-loader/pkg/migrate"
	"github.com/user/go-frontol-loader/pkg/models"
	"github.com/user/go-frontol-loader/pkg/operations"
	"github.com/user/go-frontol-loader/pkg/validation"
)

// maxLoadRequestBodyBytes ограничивает размер тела POST /api/load.
// Тело содержит только {"date": "YYYY-MM-DD"}, поэтому 64 КБ с большим запасом.
const maxLoadRequestBodyBytes = 64 << 10

// WebhookRequest представляет запрос к webhook
type WebhookRequest struct {
	Date string `json:"date"`
}

// WebhookResponse представляет ответ webhook
type WebhookResponse struct {
	Status    string `json:"status"`
	Date      string `json:"date"`
	Message   string `json:"message,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

func requestIDFromRequest(r *http.Request) string {
	if requestID := r.Header.Get("X-Request-ID"); requestID != "" {
		return requestID
	}
	return fmt.Sprintf("req_%d", time.Now().UnixNano())
}

// webhookHandler обрабатывает POST запросы к /api/load
func (s *Server) webhookHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	requestID := requestIDFromRequest(r)
	operationID := logger.NewOperationID()
	ctx := r.Context()
	log := s.logger.WithRequestID(requestID).WithOperationID(operationID)
	audit := newRequestAudit(requestID, operationID, "/api/load", string(OperationTypeLoad), r)

	logAPIRequestReceived(ctx, log, audit)

	// Читаем тело запроса с ограничением размера, чтобы большой запрос не исчерпал память
	r.Body = http.MaxBytesReader(w, r.Body, maxLoadRequestBodyBytes)
	body, err := io.ReadAll(r.Body)
	if maxErr, ok := errors.AsType[*http.MaxBytesError](err); ok {
		log.WarnContext(ctx, "Request body too large",
			"limit_bytes", maxErr.Limit,
			"event", "request_body_too_large",
		)
		logAPIRequestRejected(ctx, log, audit, http.StatusRequestEntityTooLarge, "request_body_too_large")
		http.Error(w, "Request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil {
		log.ErrorContext(ctx, "Error reading request body",
			"error", err.Error(),
			"event", "request_read_error",
		)
		logAPIRequestRejected(ctx, log, audit, http.StatusBadRequest, "request_body_read_error")
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	defer func() {
		if err := r.Body.Close(); err != nil {
			log.WarnContext(ctx, "Failed to close request body",
				"error", err.Error(),
				"event", "request_body_close_error",
			)
		}
	}()

	// Парсим JSON
	var req WebhookRequest
	if err := json.Unmarshal(body, &req); err != nil {
		log.ErrorContext(ctx, "Error parsing JSON",
			"error", err.Error(),
			"event", "json_parse_error",
		)
		logAPIRequestRejected(ctx, log, audit, http.StatusBadRequest, "invalid_json")
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	// Валидируем дату используя validation framework
	// Сегодняшнюю дату не грузим: до закрытия смены ответ неполный, а строки,
	// которые касса потом уберёт, остались бы в БД (удалений при перезаливке нет).
	today := time.Now().Format("2006-01-02")
	date := req.Date
	if date == "" {
		date = time.Now().AddDate(0, 0, -1).Format("2006-01-02")
	} else {
		// Создаем композитный валидатор для даты
		dateValidator := validation.NewComposite(
			validation.DateFormat("date", "2006-01-02"),
			validation.NotInFuture("date", "2006-01-02"),
		)

		if err := dateValidator.Validate(date); err != nil {
			log.ErrorContext(ctx, "Date validation failed",
				"date", date,
				"error", err.Error(),
				"event", "date_validation_error",
			)
			logAPIRequestRejected(ctx, log, audit, http.StatusBadRequest, "invalid_date", "date", date)
			http.Error(w, fmt.Sprintf("Invalid date: %v", err), http.StatusBadRequest)
			return
		}
		if date >= today {
			logAPIRequestRejected(ctx, log, audit, http.StatusBadRequest, "invalid_date", "date", date)
			http.Error(w, "Invalid date: date must be before today", http.StatusBadRequest)
			return
		}
	}

	// Добавляем запрос в очередь для типа операции "load"
	queueItem := &QueueItem{
		RequestID:     requestID,
		OperationID:   operationID,
		Date:          date,
		OperationType: OperationTypeLoad,
		Trigger:       TriggerAPI,
		Logger:        log,
		CreatedAt:     time.Now(),
	}

	if err := s.enqueueLoad(ctx, queueItem); err != nil {
		log.ErrorContext(ctx, "Failed to enqueue request",
			"error", err.Error(),
			"operation_type", OperationTypeLoad,
			"date", date,
			"queue_size", s.queueManager.GetQueueSize(OperationTypeLoad),
			"event", "queue_enqueue_error",
		)
		logAPIRequestRejected(ctx, log, audit, http.StatusServiceUnavailable, "queue_unavailable",
			"date", date,
			"queue_size_for_operation", s.queueManager.GetQueueSize(OperationTypeLoad),
			"total_queue_size", s.queueManager.GetTotalSize(),
		)
		http.Error(w, "Service unavailable: queue is full", http.StatusServiceUnavailable)
		return
	}

	// Отвечаем клиенту немедленно
	response := WebhookResponse{
		Status:    "queued",
		Date:      date,
		Message:   "Request added to queue",
		RequestID: requestID,
	}

	w.Header().Set("X-Operation-ID", operationID)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	if err := json.NewEncoder(w).Encode(response); err != nil {
		log.ErrorContext(ctx, "Error encoding response",
			"error", err.Error(),
			"event", "response_encode_error",
		)
		return
	}

	log.InfoContext(ctx, "Request added to operation queue",
		"log_kind", "operational",
		"operation_type", OperationTypeLoad,
		"date", date,
		"queue_size_for_operation", s.queueManager.GetQueueSize(OperationTypeLoad),
		"total_queue_size", s.queueManager.GetTotalSize(),
		"event", "request_queued",
	)
	logAPIRequestCompleted(ctx, log, audit, http.StatusAccepted, "queued",
		"date", date,
		"queue_size_for_operation", s.queueManager.GetQueueSize(OperationTypeLoad),
		"total_queue_size", s.queueManager.GetTotalSize(),
	)
}

// downloadHandler обрабатывает запросы на скачивание данных по кассе и дате
func (s *Server) downloadHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	ctx := r.Context()
	requestID := requestIDFromRequest(r)
	operationID := logger.NewOperationID()
	log := s.logger.WithRequestID(requestID).WithOperationID(operationID)
	audit := newRequestAudit(requestID, operationID, "/api/files", string(OperationTypeDownload), r)
	logAPIRequestReceived(ctx, log, audit)

	// Получаем параметры из query string
	sourceFolder := r.URL.Query().Get("source_folder")
	date := r.URL.Query().Get("date")

	// Валидация параметров используя validation framework
	// Валидация source_folder
	sourceFolderValidator := validation.NewComposite(
		validation.Required("source_folder"),
		validation.KassaCode("source_folder"),
	)
	if err := sourceFolderValidator.Validate(sourceFolder); err != nil {
		log.ErrorContext(ctx, "source_folder validation failed",
			"source_folder", sourceFolder,
			"error", err.Error(),
			"event", "source_folder_validation_error",
		)
		logAPIRequestRejected(ctx, log, audit, http.StatusBadRequest, "invalid_source_folder", "source_folder", sourceFolder)
		http.Error(w, fmt.Sprintf("Invalid source_folder: %v", err), http.StatusBadRequest)
		return
	}

	// Валидация даты
	dateValidator := validation.NewComposite(
		validation.Required("date"),
		validation.DateFormat("date", "2006-01-02"),
		validation.NotInFuture("date", "2006-01-02"),
	)
	if err := dateValidator.Validate(date); err != nil {
		log.ErrorContext(ctx, "date validation failed",
			"date", date,
			"error", err.Error(),
			"event", "date_validation_error",
		)
		logAPIRequestRejected(ctx, log, audit, http.StatusBadRequest, "invalid_date", "date", date)
		http.Error(w, fmt.Sprintf("Invalid date: %v", err), http.StatusBadRequest)
		return
	}

	log.InfoContext(ctx, "Download request received",
		"log_kind", "operational",
		"source_folder", sourceFolder,
		"date", date,
		"event", "download_request",
	)
	s.trackOperation(ctx, operations.Record{
		OperationID:   operationID,
		RequestID:     requestID,
		OperationType: string(OperationTypeDownload),
		Status:        operations.StatusProcessing,
		Date:          date,
		SourceFolder:  sourceFolder,
		Component:     "webhook-server",
		StartedAt:     time.Now(),
		UpdatedAt:     time.Now(),
	})

	if s.stopping.Load() {
		now := time.Now()
		s.trackOperation(ctx, operations.Record{
			OperationID:   operationID,
			RequestID:     requestID,
			OperationType: string(OperationTypeDownload),
			Status:        operations.StatusFailed,
			Date:          date,
			SourceFolder:  sourceFolder,
			Component:     "webhook-server",
			UpdatedAt:     now,
			FinishedAt:    &now,
			ErrorMessage:  "server is shutting down",
			FailedStage:   "download_shutdown_guard",
		})
		log.WarnContext(ctx, "Rejecting download request during shutdown",
			"source_folder", sourceFolder,
			"date", date,
			"event", "download_rejected_shutdown",
		)
		logAPIRequestRejected(ctx, log, audit, http.StatusServiceUnavailable, "server_shutting_down",
			"source_folder", sourceFolder,
			"date", date,
		)
		http.Error(w, "Service unavailable: server is shutting down", http.StatusServiceUnavailable)
		return
	}

	log.InfoContext(ctx, "Starting synchronous download request",
		"log_kind", "operational",
		"operation_id", operationID,
		"date", date,
		"source_folder", sourceFolder,
		"event", "download_request_processing",
	)
	w.Header().Set("X-Operation-ID", operationID)
	result := s.processDownloadRequest(ctx, log, w, sourceFolder, date)
	now := time.Now()
	status := operations.StatusCompleted
	failedStage := ""
	errMsg := ""
	if result.StatusCode >= 400 {
		status = operations.StatusFailed
		failedStage = "download"
		errMsg = result.Outcome
	}
	s.trackOperation(ctx, operations.Record{
		OperationID:   operationID,
		RequestID:     requestID,
		OperationType: string(OperationTypeDownload),
		Status:        status,
		Date:          date,
		SourceFolder:  sourceFolder,
		Component:     "webhook-server",
		UpdatedAt:     now,
		FinishedAt:    &now,
		ErrorMessage:  errMsg,
		FailedStage:   failedStage,
	})
	if result.StatusCode >= 400 {
		logAPIRequestRejected(ctx, log, audit, result.StatusCode, result.Outcome,
			"source_folder", sourceFolder,
			"date", date,
			"rows_retrieved", result.RowsRetrieved,
			"rows_written", result.RowsWritten,
			"rows_skipped", result.RowsSkipped,
		)
		return
	}
	logAPIRequestCompleted(ctx, log, audit, result.StatusCode, result.Outcome,
		"source_folder", sourceFolder,
		"date", date,
		"rows_retrieved", result.RowsRetrieved,
		"rows_written", result.RowsWritten,
		"rows_skipped", result.RowsSkipped,
		"skipped_ids_truncated", result.SkippedIDsTruncated,
	)
}

func main() {
	defaultLogger := logger.New(logger.Config{
		Level:   "info",
		Format:  os.Getenv("LOG_FORMAT"),
		Output:  os.Stdout,
		Backend: os.Getenv("LOG_BACKEND"),
	})
	slog.SetDefault(defaultLogger.Logger)

	// Загружаем конфигурацию
	cfg, err := config.LoadConfig("WEBHOOK_BEARER_TOKEN", "BIND_ADDRESS")
	if err != nil {
		slog.Error("Failed to load configuration",
			"error", err.Error(),
		)
		os.Exit(1)
	}

	// Миграции при старте: отдельного контейнера migrate нет. Конкурентный запуск
	// защищён блокировкой golang-migrate; при ошибке выходим, Docker перезапустит.
	if err := migrateUp(cfg); err != nil {
		slog.Error("Database migrations failed",
			"error", err.Error(),
			"event", "migrations_failed",
		)
		os.Exit(1)
	}

	// Создаем и запускаем сервер
	server := NewServer(cfg)
	if err := server.Run(); err != nil {
		slog.Error("Server failed",
			"error", err.Error(),
		)
		os.Exit(1)
	}
}

func migrateUp(cfg *models.Config) error {
	m, err := migrate.NewMigrator(cfg)
	if err != nil {
		return err
	}
	if err := m.Up(); err != nil {
		_ = m.Close()
		return err
	}
	status := m.GetStatus()
	slog.Info("Database migrations applied",
		"version", status.Version,
		"dirty", status.Dirty,
		"event", "migrations_applied",
	)
	return m.Close()
}
