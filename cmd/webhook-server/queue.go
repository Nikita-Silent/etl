package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/user/go-frontol-loader/pkg/logger"
	"github.com/user/go-frontol-loader/pkg/models"
	"github.com/user/go-frontol-loader/pkg/operations"
	"github.com/user/go-frontol-loader/pkg/pipeline"
)

// OperationType представляет тип операции.
type OperationType string

const (
	OperationTypeLoad     OperationType = "load"
	OperationTypeDownload OperationType = "download"
)

// Trigger описывает источник запуска операции.
type Trigger string

const (
	TriggerAPI      Trigger = "api"
	TriggerSchedule Trigger = "schedule"
)

// QueueItem представляет элемент очереди запросов.
type QueueItem struct {
	RequestID     string
	OperationID   string
	Date          string
	OperationType OperationType
	Trigger       Trigger
	SourceFolder  string
	Logger        *logger.Logger
	CreatedAt     time.Time
}

// OperationQueue представляет очередь запросов для конкретного типа операции.
type OperationQueue struct {
	operationType OperationType
	queue         chan *QueueItem
	mu            sync.Mutex
	workerStarted bool
	closed        bool
}

func NewOperationQueue(operationType OperationType, size int) *OperationQueue {
	if size <= 0 {
		size = 100
	}
	return &OperationQueue{
		operationType: operationType,
		queue:         make(chan *QueueItem, size),
	}
}

func (oq *OperationQueue) Enqueue(item *QueueItem) error {
	oq.mu.Lock()
	defer oq.mu.Unlock()
	if oq.closed {
		return fmt.Errorf("queue is closed for operation type %s", oq.operationType)
	}
	select {
	case oq.queue <- item:
		return nil
	default:
		return fmt.Errorf("queue is full for operation type %s", oq.operationType)
	}
}

func (oq *OperationQueue) Size() int {
	return len(oq.queue)
}

func (oq *OperationQueue) Stop() {
	oq.mu.Lock()
	defer oq.mu.Unlock()
	if oq.closed {
		return
	}
	oq.closed = true
	close(oq.queue)
}

// RequestQueueManager управляет очередями по типам операций.
type RequestQueueManager struct {
	operationQueues map[OperationType]*OperationQueue
	mu              sync.RWMutex
	queueSize       int
}

// Server представляет веб-сервер.
type Server struct {
	config       *models.Config
	logger       *logger.Logger
	queueManager *RequestQueueManager
	workerWg     sync.WaitGroup
	httpServer   *http.Server
	stopping     atomic.Bool
	opStore      *operations.Store

	stopScheduler context.CancelFunc
	schedulerWg   sync.WaitGroup
}

func NewRequestQueueManager(queueSize int) *RequestQueueManager {
	return &RequestQueueManager{
		operationQueues: make(map[OperationType]*OperationQueue),
		queueSize:       queueSize,
	}
}

func (rqm *RequestQueueManager) GetOrCreateQueue(operationType OperationType) *OperationQueue {
	rqm.mu.Lock()
	defer rqm.mu.Unlock()

	if queue, exists := rqm.operationQueues[operationType]; exists {
		return queue
	}

	queue := NewOperationQueue(operationType, rqm.queueSize)
	rqm.operationQueues[operationType] = queue
	return queue
}

func (rqm *RequestQueueManager) Enqueue(item *QueueItem) error {
	queue := rqm.GetOrCreateQueue(item.OperationType)
	return queue.Enqueue(item)
}

func (rqm *RequestQueueManager) StartWorkerForOperation(operationType OperationType, server *Server) {
	rqm.mu.Lock()
	queue, exists := rqm.operationQueues[operationType]
	if !exists {
		rqm.mu.Unlock()
		return
	}

	if queue.workerStarted {
		rqm.mu.Unlock()
		return
	}
	queue.workerStarted = true
	rqm.mu.Unlock()

	server.workerWg.Go(func() {

		server.logger.Info("Operation queue worker started",
			"operation_type", operationType,
			"event", "operation_queue_worker_started",
		)

		for item := range queue.queue {
			item.Logger.Info("Taking next request from operation queue",
				"request_id", item.RequestID,
				"operation_id", item.OperationID,
				"operation_type", operationType,
				"date", item.Date,
				"queue_size", queue.Size(),
				"event", "operation_queue_item_taken",
			)
			server.processQueueItem(item)
		}

		server.logger.Info("Operation queue worker stopped",
			"operation_type", operationType,
			"event", "operation_queue_worker_stopped",
		)
	})
}

func (rqm *RequestQueueManager) GetQueueSize(operationType OperationType) int {
	rqm.mu.RLock()
	defer rqm.mu.RUnlock()

	if queue, exists := rqm.operationQueues[operationType]; exists {
		return queue.Size()
	}
	return 0
}

func (rqm *RequestQueueManager) GetTotalSize() int {
	rqm.mu.RLock()
	defer rqm.mu.RUnlock()

	total := 0
	for _, queue := range rqm.operationQueues {
		total += queue.Size()
	}
	return total
}

func (rqm *RequestQueueManager) GetActiveOperationsCount() int {
	rqm.mu.RLock()
	defer rqm.mu.RUnlock()
	return len(rqm.operationQueues)
}

func (rqm *RequestQueueManager) StopAll() {
	rqm.mu.Lock()
	defer rqm.mu.Unlock()

	for _, queue := range rqm.operationQueues {
		queue.Stop()
	}
}

func (s *Server) enqueue(item *QueueItem) error {
	if s.stopping.Load() {
		return fmt.Errorf("server is shutting down")
	}
	if err := s.queueManager.Enqueue(item); err != nil {
		return err
	}
	s.queueManager.StartWorkerForOperation(item.OperationType, s)
	return nil
}

// enqueueLoad ставит загрузку в очередь и фиксирует ее в реестре операций.
func (s *Server) enqueueLoad(ctx context.Context, item *QueueItem) error {
	// Статус queued сохраняем до постановки в очередь: иначе воркер может успеть
	// записать processing/completed раньше, и queued перезапишет более поздний статус.
	s.trackOperation(ctx, operations.Record{
		OperationID:   item.OperationID,
		RequestID:     item.RequestID,
		OperationType: string(OperationTypeLoad),
		Status:        operations.StatusQueued,
		Date:          item.Date,
		Component:     "webhook-server",
		StartedAt:     item.CreatedAt,
		UpdatedAt:     time.Now(),
	})

	if err := s.enqueue(item); err != nil {
		now := time.Now()
		s.trackOperation(ctx, operations.Record{
			OperationID:   item.OperationID,
			RequestID:     item.RequestID,
			OperationType: string(OperationTypeLoad),
			Status:        operations.StatusFailed,
			Date:          item.Date,
			Component:     "webhook-server",
			StartedAt:     item.CreatedAt,
			UpdatedAt:     now,
			FinishedAt:    &now,
			ErrorMessage:  err.Error(),
			FailedStage:   "enqueue",
		})
		return err
	}
	return nil
}

func NewServer(cfg *models.Config) *Server {
	loggerInstance := logger.New(logger.Config{
		Level:   cfg.LogLevel,
		Format:  cfg.LogFormat,
		Output:  os.Stdout,
		Backend: cfg.LogBackend,
	})
	slog.SetDefault(loggerInstance.Logger)

	return &Server{
		config:       cfg,
		logger:       loggerInstance.WithComponent("webhook-server"),
		queueManager: NewRequestQueueManager(100),
		opStore:      operations.NewStore(cfg, loggerInstance),
	}
}

func (s *Server) processQueueItem(item *QueueItem) {
	ctx := context.Background()
	log := item.Logger
	processingStartTime := time.Now()

	log.InfoContext(ctx, "=== STARTING REQUEST PROCESSING ===",
		"request_id", item.RequestID,
		"operation_id", item.OperationID,
		"operation_type", item.OperationType,
		"date", item.Date,
		"queue_wait_time", time.Since(item.CreatedAt).String(),
		"queue_size_before", s.queueManager.GetQueueSize(item.OperationType),
		"total_queue_size", s.queueManager.GetTotalSize(),
		"event", "queue_item_processing_start",
	)
	s.trackOperation(ctx, operations.Record{
		OperationID:   item.OperationID,
		RequestID:     item.RequestID,
		OperationType: string(item.OperationType),
		Status:        operations.StatusProcessing,
		Date:          item.Date,
		SourceFolder:  item.SourceFolder,
		Component:     "webhook-server",
		UpdatedAt:     time.Now(),
	})

	switch item.OperationType {
	case OperationTypeLoad:
		runCtx := context.Background()
		if item.Trigger == TriggerSchedule {
			if s.skipLoadedScheduledDate(ctx, item) {
				break
			}
			// Предпроверка выше идёт до блокировки папок: CLI мог загрузить дату,
			// пока задача ждала. Папки, загруженные после постановки, пропускаются под блокировкой.
			runCtx = pipeline.WithSkipFoldersLoadedSince(runCtx, item.CreatedAt)
		}
		s.runETLPipeline(runCtx, item.OperationID, item.RequestID, item.Date, item.Trigger, log)
	default:
		now := time.Now()
		s.trackOperation(ctx, operations.Record{
			OperationID:   item.OperationID,
			RequestID:     item.RequestID,
			OperationType: string(item.OperationType),
			Status:        operations.StatusFailed,
			Date:          item.Date,
			SourceFolder:  item.SourceFolder,
			Component:     "webhook-server",
			UpdatedAt:     now,
			FinishedAt:    &now,
			ErrorMessage:  "unknown operation type",
			FailedStage:   "queue_dispatch",
		})
		log.ErrorContext(ctx, "Unknown operation type",
			"operation_type", item.OperationType,
			"event", "unknown_operation_type",
		)
	}

	processingDuration := time.Since(processingStartTime)

	log.InfoContext(ctx, "=== REQUEST PROCESSING COMPLETED ===",
		"request_id", item.RequestID,
		"operation_id", item.OperationID,
		"operation_type", item.OperationType,
		"date", item.Date,
		"processing_duration", processingDuration.String(),
		"queue_size_after", s.queueManager.GetQueueSize(item.OperationType),
		"total_queue_size", s.queueManager.GetTotalSize(),
		"event", "queue_item_processing_completed",
	)

	log.InfoContext(ctx, "Request removed from operation queue, next request for this operation type will be processed",
		"request_id", item.RequestID,
		"operation_id", item.OperationID,
		"operation_type", item.OperationType,
		"event", "queue_item_removed",
	)
}

// skipLoadedScheduledDate: плановая задача могла простоять в очереди, пока дату
// закрыл другой запуск. Тогда не перезапрашиваем кассы. Ручной /api/load не проверяется.
func (s *Server) skipLoadedScheduledDate(ctx context.Context, item *QueueItem) bool {
	done, err := loadCompletedFunc(ctx, s, item.Date)
	if err != nil {
		// Загрузка идемпотентна: при сомнении запускаем.
		item.Logger.WarnContext(ctx, "Failed to check registry before scheduled load, running it",
			"date", item.Date,
			"error", err.Error(),
			"event", "scheduler_precheck_failed",
		)
		return false
	}
	if !done {
		return false
	}
	now := time.Now()
	s.trackOperation(ctx, operations.Record{
		OperationID:   item.OperationID,
		RequestID:     item.RequestID,
		OperationType: string(item.OperationType),
		Status:        operations.StatusSkipped,
		Date:          item.Date,
		Component:     "webhook-server",
		UpdatedAt:     now,
		FinishedAt:    &now,
		ErrorMessage:  "date already loaded",
		FailedStage:   "already_completed",
	})
	item.Logger.InfoContext(ctx, "Scheduled load skipped: date already loaded",
		"date", item.Date,
		"event", "scheduler_load_skipped",
	)
	return true
}

func (s *Server) trackOperation(ctx context.Context, record operations.Record) {
	if s == nil || s.opStore == nil {
		return
	}
	if record.OperationID == "" {
		return
	}
	if err := s.opStore.Update(ctx, record); err != nil {
		s.logger.WarnContext(ctx, "Failed to persist operation lifecycle update",
			"operation_id", record.OperationID,
			"status", record.Status,
			"error", err.Error(),
			"event", "operation_lifecycle_persist_warning",
		)
	}
}

func (s *Server) Stop() {
	if !s.stopping.CompareAndSwap(false, true) {
		return
	}

	shutdownTimeout := s.config.EffectiveShutdownTimeout()
	s.logger.Info("Initiating graceful shutdown",
		"shutdown_timeout", shutdownTimeout.String(),
		"event", "server_stopping",
	)

	// Планировщик останавливаем до закрытия очередей, чтобы он не ставил новые задания.
	if s.stopScheduler != nil {
		s.stopScheduler()
	}
	s.schedulerWg.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	done := make(chan struct{})

	go func() {
		if s.httpServer != nil {
			if err := s.httpServer.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
				s.logger.Warn("HTTP server shutdown returned error",
					"error", err.Error(),
					"event", "http_server_shutdown_error",
				)
			}
		}

		totalQueueSize := s.queueManager.GetTotalSize()
		if totalQueueSize > 0 {
			s.logger.Info("Draining queues before shutdown",
				"total_queue_size", totalQueueSize,
				"load_queue_size", s.queueManager.GetQueueSize(OperationTypeLoad),
				"download_queue_size", s.queueManager.GetQueueSize(OperationTypeDownload),
				"event", "queue_draining_start",
			)
		}

		s.queueManager.StopAll()
		s.workerWg.Wait()
		if s.opStore != nil {
			s.opStore.Close()
		}

		remainingQueueSize := s.queueManager.GetTotalSize()
		if remainingQueueSize > 0 {
			s.logger.Warn("Shutdown completed with items remaining in queue",
				"remaining_queue_size", remainingQueueSize,
				"event", "queue_not_fully_drained",
			)
		} else {
			s.logger.Info("All queues drained successfully",
				"event", "queue_drained",
			)
		}

		close(done)
	}()

	select {
	case <-done:
		s.logger.Info("Graceful shutdown completed successfully",
			"event", "server_stopped",
		)
	case <-ctx.Done():
		s.logger.Warn("Shutdown timeout reached, forcing shutdown",
			"timeout", shutdownTimeout.String(),
			"remaining_queue_size", s.queueManager.GetTotalSize(),
			"event", "shutdown_timeout",
		)
	}
}
