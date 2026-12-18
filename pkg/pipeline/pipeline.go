package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	ftplib "github.com/jlaffaye/ftp"
	"github.com/user/go-frontol-loader/pkg/db"
	"github.com/user/go-frontol-loader/pkg/ftp"
	"github.com/user/go-frontol-loader/pkg/models"
	"github.com/user/go-frontol-loader/pkg/parser"
	"github.com/user/go-frontol-loader/pkg/repository"
)

type fileLoader interface {
	LoadFileData(ctx context.Context, transactions models.ParsedTransactions) error
	LoadFileDataWithState(ctx context.Context, fileState *models.FileLoadState, transactions models.ParsedTransactions) error
	GetFileLoadState(ctx context.Context, logicalKey string) (*models.FileLoadState, error)
	FolderLoadedSince(ctx context.Context, sourceFolder, requestedDate string, since time.Time) (bool, error)
	TouchFileLoadState(ctx context.Context, logicalKey string) error
	GetFileParseFailure(ctx context.Context, logicalKey, contentHash string) (*models.FileParseFailure, error)
	RecordFileParseFailure(ctx context.Context, failure models.FileParseFailure) error
}

type skipLoadedSinceKey struct{}

// WithSkipFoldersLoadedSince makes Run skip a folder that another run (CLI or
// webhook) loaded for the same date after since. Checked under the folder lock,
// so a scheduled run waiting on that lock does not re-request a loaded date.
func WithSkipFoldersLoadedSince(ctx context.Context, since time.Time) context.Context {
	return context.WithValue(ctx, skipLoadedSinceKey{}, since)
}

type PipelineStatus string

const (
	PipelineStatusCompleted PipelineStatus = "completed"
	PipelineStatusPartial   PipelineStatus = "partial"
	PipelineStatusFailed    PipelineStatus = "failed"
)

const maxErrorSamples = 5

var processFilesFromFTPFunc func(context.Context, ftp.FTPClient, fileLoader, folderLocker, *models.Config, string, *slog.Logger) (*ProcessingStats, error) = processFilesFromFTP

type PipelineIssueSample struct {
	Stage string `json:"stage"`
	File  string `json:"file,omitempty"`
	Path  string `json:"path,omitempty"`
	Error string `json:"error,omitempty"`
}

// TransactionTypeStats представляет статистику по типу транзакций
type TransactionTypeStats struct {
	TableName string `json:"table_name"`
	Count     int    `json:"count"`
}

type KassaProcessingStats struct {
	KassaCode        string `json:"kassa_code"`
	FolderName       string `json:"folder_name"`
	SourceFolder     string `json:"source_folder"`
	Status           string `json:"status,omitempty"`
	RequestPath      string `json:"request_path,omitempty"`
	ResponsePath     string `json:"response_path"`
	FilesFound       int    `json:"files_found"`
	FilesQueued      int    `json:"files_queued"`
	FilesProcessed   int    `json:"files_processed"`
	FilesSkipped     int    `json:"files_skipped"`
	FilesRecovered   int    `json:"files_recovered,omitempty"`
	FilesEmpty       int    `json:"files_empty,omitempty"`
	FilesFailed      int    `json:"files_failed,omitempty"`
	DeletedRequests  int    `json:"deleted_requests,omitempty"`
	DeletedResponses int    `json:"deleted_responses,omitempty"`
	LockWait         string `json:"lock_wait,omitempty"`
	LastIssueStage   string `json:"last_issue_stage,omitempty"`
	LastIssueMessage string `json:"last_issue_message,omitempty"`
}

// PipelineResult содержит результат выполнения ETL-конвейера
type PipelineResult struct {
	StartTime          time.Time              `json:"start_time"`
	EndTime            time.Time              `json:"end_time"`
	Duration           string                 `json:"duration"`
	Date               string                 `json:"date"`
	Status             PipelineStatus         `json:"status"`
	FilesProcessed     int                    `json:"files_processed"`
	FilesSkipped       int                    `json:"files_skipped"`
	FilesRecovered     int                    `json:"files_recovered,omitempty"`
	FilesEmpty         int                    `json:"files_empty,omitempty"` // ответы из одной шапки: день без продаж
	TransactionsLoaded int                    `json:"transactions_loaded"`
	Errors             int                    `json:"errors"`
	Success            bool                   `json:"success"`
	ErrorMessage       string                 `json:"error_message,omitempty"`
	ErrorBreakdown     map[string]int         `json:"error_breakdown,omitempty"`
	ErrorSamples       []PipelineIssueSample  `json:"error_samples,omitempty"`
	KassaDetails       []KassaProcessingStats `json:"kassa_details,omitempty"`
	TransactionDetails []TransactionTypeStats `json:"transaction_details,omitempty"` // Детальная информация по типам транзакций
}

// Run выполняет полный ETL-конвейер для указанной даты
func Run(ctx context.Context, logger *slog.Logger, cfg *models.Config, date string) (*PipelineResult, error) {
	result := &PipelineResult{
		StartTime: time.Now(),
		Date:      date,
		Status:    PipelineStatusFailed,
		Success:   false,
	}
	defer finalizeResult(result)

	logger.InfoContext(ctx, "Starting ETL pipeline",
		"log_kind", "operational",
		"date", date,
		"kassa_count", len(cfg.KassaStructure),
		"ftp_pool_size", cfg.FTPPoolSize,
		"event", "etl_start",
	)

	// Инициализация базы данных
	database, err := db.NewPool(cfg)
	if err != nil {
		result.ErrorMessage = fmt.Sprintf("Failed to connect to database: %v", err)
		logger.ErrorContext(ctx, "Failed to connect to database",
			"error", err.Error(),
			"event", "db_connection_failed",
		)
		return result, err
	}
	defer database.Close()

	// Инициализация FTP connection pool
	ftpClient, err := ftp.NewPool(cfg, cfg.FTPPoolSize)
	if err != nil {
		result.ErrorMessage = fmt.Sprintf("Failed to create FTP pool: %v", err)
		logger.ErrorContext(ctx, "Failed to create FTP pool",
			"error", err.Error(),
			"event", "ftp_pool_creation_failed",
		)
		return result, err
	}
	defer func() {
		if err := ftpClient.Close(); err != nil {
			logger.WarnContext(ctx, "Failed to close FTP pool",
				"error", err.Error(),
				"event", "ftp_pool_close_error",
			)
		}
	}()

	// Инициализация загрузчика
	loader := repository.NewLoader(database)

	// Блокировка папок между процессами (webhook-server, CLI loader) через PostgreSQL
	locker := newPgFolderLocker(defaultFolderLocks, database.ConnectDedicated)

	return runWithClients(ctx, logger, cfg, date, ftpClient, loader, locker, result)

}

func runWithClients(ctx context.Context, logger *slog.Logger, cfg *models.Config, date string, ftpClient ftp.FTPClient, loader fileLoader, locker folderLocker, result *PipelineResult) (*PipelineResult, error) {
	issues := newIssueCollector()

	// Шаг 1: Координация загрузки по каждой папке отдельно.
	logger.InfoContext(ctx, "Step 1: Coordinating per-folder FTP lifecycle",
		"event", "etl_step_4",
	)
	logger.DebugContext(ctx, "FTP configuration",
		"ftp_request_dir", cfg.FTPRequestDir,
		"ftp_response_dir", cfg.FTPResponseDir,
		"kassa_structure", fmt.Sprintf("%v", cfg.KassaStructure),
	)

	stats, err := processFilesFromFTPFunc(ctx, ftpClient, loader, locker, cfg, date, logger)
	if err != nil {
		result.ErrorMessage = fmt.Sprintf("Failed to process files from FTP: %v", err)
		issues.Merge(stats)
		result.Errors = issues.Total()
		result.ErrorBreakdown = issues.CloneBreakdown()
		result.ErrorSamples = issues.CloneSamples()
		logger.ErrorContext(ctx, "Failed to process files from FTP",
			"error", err.Error(),
			"event", "etl_step_4_error",
		)
		return result, err
	}

	// Обновляем результат
	result.FilesProcessed = stats.FilesProcessed
	result.FilesSkipped = stats.FilesSkipped
	result.FilesRecovered = stats.FilesRecovered
	result.FilesEmpty = stats.FilesEmpty
	result.TransactionsLoaded = stats.TransactionsLoaded
	issues.Merge(stats)
	result.Errors = issues.Total()
	result.ErrorBreakdown = issues.CloneBreakdown()
	result.ErrorSamples = issues.CloneSamples()
	result.KassaDetails = stats.KassaDetails
	result.TransactionDetails = stats.TransactionDetails
	result.Status = PipelineStatusCompleted
	if result.Errors > 0 {
		result.Status = PipelineStatusPartial
		result.ErrorMessage = issues.Summary()
	}
	result.Success = result.Status == PipelineStatusCompleted

	logMethod := logger.InfoContext
	message := "ETL pipeline completed successfully"
	if result.Status == PipelineStatusPartial {
		logMethod = logger.WarnContext
		message = "ETL pipeline completed with recoverable errors"
	}
	logMethod(ctx, message,
		"log_kind", "operational",
		"date", date,
		"status", result.Status,
		"files_processed", result.FilesProcessed,
		"files_skipped", result.FilesSkipped,
		"files_recovered", result.FilesRecovered,
		"files_empty", result.FilesEmpty,
		"transactions_loaded", result.TransactionsLoaded,
		"errors", result.Errors,
		"kassa_details", result.KassaDetails,
		"event", "etl_complete",
	)
	durationMs := time.Since(result.StartTime).Milliseconds()
	logger.InfoContext(ctx, "ETL run summary",
		"log_kind", "operational",
		"date", date,
		"status", result.Status,
		"duration_ms", durationMs,
		"files_processed", result.FilesProcessed,
		"files_skipped", result.FilesSkipped,
		"files_recovered", result.FilesRecovered,
		"files_empty", result.FilesEmpty,
		"transactions_loaded", result.TransactionsLoaded,
		"errors", result.Errors,
		"kassa_count", len(result.KassaDetails),
		"event", "etl_run_summary",
	)
	for _, detail := range result.KassaDetails {
		if detail.FilesFound == 0 && detail.FilesProcessed == 0 && detail.FilesFailed == 0 && detail.FilesRecovered == 0 {
			continue
		}
		logger.InfoContext(ctx, "ETL kassa summary",
			"log_kind", "operational",
			"date", date,
			"kassa_code", detail.KassaCode,
			"folder_name", detail.FolderName,
			"source_folder", detail.SourceFolder,
			"status", detail.Status,
			"files_found", detail.FilesFound,
			"files_queued", detail.FilesQueued,
			"files_processed", detail.FilesProcessed,
			"files_skipped", detail.FilesSkipped,
			"files_recovered", detail.FilesRecovered,
			"files_empty", detail.FilesEmpty,
			"files_failed", detail.FilesFailed,
			"deleted_requests", detail.DeletedRequests,
			"deleted_responses", detail.DeletedResponses,
			"lock_wait", detail.LockWait,
			"last_issue_stage", detail.LastIssueStage,
			"event", "etl_kassa_summary",
		)
	}

	return result, nil
}

// ProcessingStats содержит статистику обработки файлов
type ProcessingStats struct {
	FilesProcessed     int
	FilesSkipped       int
	FilesRecovered     int
	FilesEmpty         int
	TransactionsLoaded int
	Errors             int
	ErrorBreakdown     map[string]int
	ErrorSamples       []PipelineIssueSample
	KassaDetails       []KassaProcessingStats
	TransactionDetails []TransactionTypeStats // Детальная статистика по типам транзакций
}

type folderRunResult struct {
	Detail             KassaProcessingStats
	ErrorBreakdown     map[string]int
	ErrorSamples       []PipelineIssueSample
	TransactionDetails map[string]int
}

// fileTask сохранен для обратной совместимости тестов пакета pipeline.
type fileTask struct {
	folder models.KassaFolder
	file   *ftplib.Entry
}

type fileProcessOutcome struct {
	LoadedTransactions int
	TransactionDetails []models.TableCount
	Recovered          bool
	Empty              bool
}

type stagedFileError struct {
	stage string
	err   error
}

func (e *stagedFileError) Error() string {
	return e.err.Error()
}

func (e *stagedFileError) Unwrap() error {
	return e.err
}

func newStagedFileError(stage string, err error) error {
	if err == nil {
		return nil
	}
	return &stagedFileError{stage: stage, err: err}
}

func stageForFileError(err error) string {
	if staged, ok := errors.AsType[*stagedFileError](err); ok {
		return staged.stage
	}
	return "file_process_error"
}

// processFilesFromFTP координирует полный цикл загрузки по каждой папке.
func processFilesFromFTP(ctx context.Context, ftpClient ftp.FTPClient, loader fileLoader, locker folderLocker, cfg *models.Config, date string, logger *slog.Logger) (*ProcessingStats, error) {
	folders := ftp.GetAllKassaFolders(cfg)

	stats := &ProcessingStats{
		TransactionDetails: make([]TransactionTypeStats, 0),
		ErrorBreakdown:     make(map[string]int),
		ErrorSamples:       make([]PipelineIssueSample, 0, maxErrorSamples),
		KassaDetails:       make([]KassaProcessingStats, 0),
	}

	var statsMutex sync.Mutex
	var wg sync.WaitGroup
	transactionDetailsMap := make(map[string]int)
	kassaDetailsMap := make(map[string]*KassaProcessingStats)
	getKassaStats := func(folder models.KassaFolder) *KassaProcessingStats {
		key := folder.KassaCode + "/" + folder.FolderName
		if detail, ok := kassaDetailsMap[key]; ok {
			return detail
		}
		detail := &KassaProcessingStats{
			KassaCode:    folder.KassaCode,
			FolderName:   folder.FolderName,
			SourceFolder: key,
			RequestPath:  folder.RequestPath,
			ResponsePath: folder.ResponsePath,
		}
		kassaDetailsMap[key] = detail
		return detail
	}

	logger.InfoContext(ctx, "Found kassa folders to process",
		"count", len(folders),
		"response_wait_delay", cfg.WaitDelayMinutes.String(),
		"lock_retry_delay", cfg.RetryDelay.String(),
		"event", "ftp_folders_found",
	)

	for _, folder := range folders {
		wg.Go(func() {
			folderStats := processFolderLoad(ctx, ftpClient, loader, locker, cfg, date, folder, logger)

			statsMutex.Lock()
			defer statsMutex.Unlock()

			stats.FilesProcessed += folderStats.Detail.FilesProcessed
			stats.FilesSkipped += folderStats.Detail.FilesSkipped
			stats.FilesRecovered += folderStats.Detail.FilesRecovered
			stats.FilesEmpty += folderStats.Detail.FilesEmpty
			for _, count := range folderStats.TransactionDetails {
				stats.TransactionsLoaded += count
			}
			for stage, count := range folderStats.ErrorBreakdown {
				stats.ErrorBreakdown[stage] += count
				stats.Errors += count
			}
			for _, sample := range folderStats.ErrorSamples {
				if len(stats.ErrorSamples) >= maxErrorSamples {
					break
				}
				stats.ErrorSamples = append(stats.ErrorSamples, sample)
			}

			detail := getKassaStats(folder)
			*detail = folderStats.Detail
			for tableName, count := range folderStats.TransactionDetails {
				transactionDetailsMap[tableName] += count
			}
		})
	}

	wg.Wait()

	// Преобразуем агрегированную статистику в слайс
	for tableName, count := range transactionDetailsMap {
		stats.TransactionDetails = append(stats.TransactionDetails, TransactionTypeStats{
			TableName: tableName,
			Count:     count,
		})
	}
	for _, detail := range kassaDetailsMap {
		stats.KassaDetails = append(stats.KassaDetails, *detail)
	}
	sort.Slice(stats.KassaDetails, func(i, j int) bool {
		return stats.KassaDetails[i].SourceFolder < stats.KassaDetails[j].SourceFolder
	})

	// Выводим финальную статистику
	logger.InfoContext(ctx, "Processing statistics",
		"log_kind", "operational",
		"files_processed", stats.FilesProcessed,
		"files_skipped", stats.FilesSkipped,
		"files_recovered", stats.FilesRecovered,
		"errors", stats.Errors,
		"kassa_details", stats.KassaDetails,
		"error_breakdown", stats.ErrorBreakdown,
		"error_samples", stats.ErrorSamples,
		"event", "processing_statistics",
	)

	return stats, nil
}

func processFolderLoad(ctx context.Context, ftpClient ftp.FTPClient, loader fileLoader, locker folderLocker, cfg *models.Config, date string, folder models.KassaFolder, logger *slog.Logger) folderRunResult {
	sourceFolder := folder.KassaCode + "/" + folder.FolderName
	result := folderRunResult{
		Detail: KassaProcessingStats{
			KassaCode:    folder.KassaCode,
			FolderName:   folder.FolderName,
			SourceFolder: sourceFolder,
			Status:       "pending",
			RequestPath:  folder.RequestPath,
			ResponsePath: folder.ResponsePath,
		},
		ErrorBreakdown:     make(map[string]int),
		TransactionDetails: make(map[string]int),
	}

	recordError := func(stage, file, path string, err error) {
		result.ErrorBreakdown[stage]++
		result.Detail.FilesFailed++
		result.Detail.Status = stage
		result.Detail.LastIssueStage = stage
		if err != nil {
			result.Detail.LastIssueMessage = err.Error()
		}
		if len(result.ErrorSamples) >= maxErrorSamples {
			return
		}
		sample := PipelineIssueSample{Stage: stage}
		if file != "" {
			sample.File = file
		}
		if path != "" {
			sample.Path = path
		}
		if err != nil {
			sample.Error = err.Error()
		}
		result.ErrorSamples = append(result.ErrorSamples, sample)
	}

	releaseLock, lockWait, err := locker.acquire(ctx, sourceFolder, cfg.RetryDelay, cfg.WaitDelayMinutes)
	if err != nil {
		recordError("folder_lock_error", "", folder.ResponsePath, err)
		result.Detail.LockWait = lockWait.String()
		return result
	}
	defer releaseLock()
	result.Detail.LockWait = lockWait.String()
	result.Detail.Status = "lock_acquired"

	if since, ok := ctx.Value(skipLoadedSinceKey{}).(time.Time); ok {
		loaded, err := loader.FolderLoadedSince(ctx, sourceFolder, date, since)
		switch {
		case err != nil:
			// Загрузка идемпотентна: при сомнении грузим.
			logger.WarnContext(ctx, "Failed to recheck folder load state under lock, loading it",
				"source_folder", sourceFolder,
				"error", err.Error(),
				"event", "folder_recheck_failed",
			)
		case loaded:
			result.Detail.Status = "already_loaded"
			logger.InfoContext(ctx, "Folder already loaded for this date by another run, skipping",
				"source_folder", sourceFolder,
				"date", date,
				"event", "folder_already_loaded",
			)
			return result
		}
	}

	deletedResponses, err := cleanupFolderPath(ctx, ftpClient, folder.ResponsePath, sourceFolder, "response", logger)
	if err != nil {
		recordError("response_cleanup_failed", "", folder.ResponsePath, err)
		return result
	}
	result.Detail.DeletedResponses = deletedResponses
	result.Detail.Status = "response_cleaned"

	remainingResponseFiles, err := ftpClient.ListFiles(folder.ResponsePath)
	if err != nil {
		recordError("response_preflight_failed", "", folder.ResponsePath, err)
		return result
	}
	if len(remainingResponseFiles) > 0 {
		recordError("response_preflight_failed", "", folder.ResponsePath, fmt.Errorf("response folder still contains %d files after cleanup", len(remainingResponseFiles)))
		return result
	}

	deletedRequests, err := cleanupFolderPath(ctx, ftpClient, folder.RequestPath, sourceFolder, "request", logger)
	if err != nil {
		recordError("request_cleanup_failed", "", folder.RequestPath, err)
		return result
	}
	result.Detail.DeletedRequests = deletedRequests
	result.Detail.Status = "request_cleaned"

	if err := ftpClient.SendRequestToKassa(folder, date); err != nil {
		recordError("request_send_failed", "", folder.RequestPath, err)
		return result
	}
	result.Detail.Status = "request_sent"

	result.Detail.Status = "waiting_response"
	allFiles, responseFiles, skippedFiles, err := waitForResponseFiles(ctx, ftpClient, folder.ResponsePath, cfg.WaitDelayMinutes, cfg.EffectiveResponsePollInterval())
	if err != nil {
		if ctx.Err() != nil {
			recordError("response_wait_canceled", "", folder.ResponsePath, err)
		} else if errors.Is(err, errResponseNotStable) {
			recordError("response_not_stable", "", folder.ResponsePath, err)
		} else {
			recordError("response_list_failed", "", folder.ResponsePath, err)
		}
		return result
	}

	result.Detail.FilesFound = len(allFiles)
	result.Detail.FilesSkipped = skippedFiles
	result.Detail.FilesQueued = len(responseFiles)

	if len(responseFiles) == 0 {
		recordError("no_response", "", folder.ResponsePath, fmt.Errorf("no processable response files found after wait"))
		return result
	}
	result.Detail.Status = "processing_response"

	for _, file := range responseFiles {
		outcome, err := processFile(ctx, ftpClient, loader, cfg, file.Name, folder, date, logger)
		if err != nil {
			recordError(stageForFileError(err), file.Name, folder.ResponsePath, err)
			continue
		}

		result.Detail.FilesProcessed++
		if outcome.Recovered {
			result.Detail.FilesRecovered++
		}
		if outcome.Empty {
			result.Detail.FilesEmpty++
		}
		for _, detail := range outcome.TransactionDetails {
			result.TransactionDetails[detail.TableName] += detail.Count
		}
		logger.InfoContext(ctx, "Successfully processed file",
			"file", file.Name,
			"source_folder", sourceFolder,
			"transactions_loaded", outcome.LoadedTransactions,
			"recovered", outcome.Recovered,
			"event", "file_process_success",
		)
	}

	if len(result.ErrorBreakdown) == 0 && result.Detail.FilesProcessed > 0 && result.Detail.FilesEmpty == result.Detail.FilesProcessed {
		result.Detail.Status = "empty"
	} else if len(result.ErrorBreakdown) == 0 {
		result.Detail.Status = "loaded"
	} else if result.Detail.FilesProcessed > 0 {
		result.Detail.Status = "partial"
	}

	return result
}

func cleanupFolderPath(ctx context.Context, ftpClient ftp.FTPClient, path, sourceFolder, folderKind string, logger *slog.Logger) (int, error) {
	files, err := ftpClient.ListFiles(path)
	if err != nil {
		logger.ErrorContext(ctx, "Failed to list folder before cleanup",
			"source_folder", sourceFolder,
			"path", path,
			"folder_kind", folderKind,
			"error", err.Error(),
			"event", "folder_cleanup_list_error",
		)
		return 0, err
	}
	if err := ftpClient.ClearDirectory(path); err != nil {
		logger.ErrorContext(ctx, "Failed to clear folder",
			"source_folder", sourceFolder,
			"path", path,
			"folder_kind", folderKind,
			"error", err.Error(),
			"event", "folder_cleanup_error",
		)
		return 0, err
	}
	logger.InfoContext(ctx, "Folder cleanup complete",
		"source_folder", sourceFolder,
		"path", path,
		"folder_kind", folderKind,
		"deleted_files", len(files),
		"event", "folder_cleanup_complete",
	)
	return len(files), nil
}

func listProcessableResponseFiles(ftpClient ftp.FTPClient, responsePath string) ([]*ftplib.Entry, []*ftplib.Entry, int, error) {
	allFiles, err := ftpClient.ListFiles(responsePath)
	if err != nil {
		return nil, nil, 0, err
	}
	responseFiles := ftp.FilterUnprocessedFiles(allFiles)
	responseFiles = ftp.FilterFilesByName(responseFiles, "SaveResult001.txt")
	return allFiles, responseFiles, len(allFiles) - len(responseFiles), nil
}

// processFile обрабатывает один файл из FTP
// Возвращает количество транзакций, детальную статистику и ошибку
// processFile скачивает, разбирает и загружает один файл ответа.
//
// Все состояние жизненного цикла хранится в PostgreSQL:
//   - etl_file_load_state (пишется в той же транзакции, что и tx_*): если содержимое
//     уже загружено, но файл не помечен на FTP (например, упал rename), повторный
//     запуск только финализирует FTP без повторной загрузки;
//   - etl_file_parse_failures: файлы, которые не удалось распарсить, в карантине
//     до изменения содержимого.
func processFile(ctx context.Context, ftpClient ftp.FTPClient, loader fileLoader, cfg *models.Config, filename string, folder models.KassaFolder, requestedDate string, logger *slog.Logger) (fileProcessOutcome, error) {
	outcome := fileProcessOutcome{}

	// Используем уникальный путь для локального файла, включая информацию о папке,
	// чтобы избежать конфликтов при параллельной обработке файлов с одинаковыми именами из разных папок
	remotePath := folder.ResponsePath + "/" + filename
	logicalKey := remotePath + "|" + requestedDate
	// Создаем уникальный локальный путь: LocalDir/KassaCode/FolderName/filename
	localPath := fmt.Sprintf("%s/%s/%s/%s", cfg.LocalDir, folder.KassaCode, folder.FolderName, filename)

	err := ftpClient.DownloadFile(remotePath, localPath)
	if err != nil {
		return outcome, newStagedFileError("file_download_error", fmt.Errorf("failed to download file: %w", err))
	}
	defer func() {
		// Очищаем локальный файл
		if err := removeFile(localPath); err != nil {
			logger.WarnContext(ctx, "Failed to remove local file",
				"file", localPath,
				"error", err.Error(),
			)
		}
	}()

	fileInfo, err := os.Stat(localPath)
	if err != nil {
		return outcome, newStagedFileError("file_stat_error", fmt.Errorf("failed to stat local file: %w", err))
	}
	if fileInfo.Size() == 0 {
		return outcome, newStagedFileError("empty_response", errors.New("response file is empty"))
	}
	// Касса могла дописывать файл после стабильного снимка: сверяем размер на FTP
	// после скачивания. Признака конца выгрузки во Frontol нет, длинную паузу
	// записи это не ловит.
	if err := checkRemoteSizeUnchanged(ftpClient, folder.ResponsePath, filename, fileInfo.Size()); err != nil {
		return outcome, newStagedFileError("response_not_stable", err)
	}

	sourceFolder := folder.KassaCode + "/" + folder.FolderName
	contentHash, err := hashLocalFile(localPath)
	if err != nil {
		return outcome, newStagedFileError("file_hash_error", fmt.Errorf("failed to hash file: %w", err))
	}
	// quarantine кладёт файл в etl_file_parse_failures: то же содержимое больше не разбирается.
	quarantine := func(stage string, cause error) error {
		failure := models.FileParseFailure{
			LogicalKey:    logicalKey,
			ContentHash:   contentHash,
			RemotePath:    remotePath,
			RequestedDate: requestedDate,
			SourceFolder:  sourceFolder,
			LastError:     cause.Error(),
		}
		if recordErr := loader.RecordFileParseFailure(ctx, failure); recordErr != nil {
			return newStagedFileError(stage, fmt.Errorf("%w (also failed to persist quarantine: %v)", cause, recordErr))
		}
		return newStagedFileError(stage, cause)
	}

	quarantined, err := loader.GetFileParseFailure(ctx, logicalKey, contentHash)
	if err != nil {
		return outcome, newStagedFileError("file_state_load_error", fmt.Errorf("failed to load parse failure state: %w", err))
	}
	if quarantined != nil {
		return outcome, newStagedFileError("file_quarantined", fmt.Errorf("file is quarantined after previous failure (attempts: %d): %s", quarantined.Attempts, quarantined.LastError))
	}

	// До быстрого пути по хешу: опоздавший ответ за другую дату не должен ни
	// грузиться под этой датой, ни финализироваться. Чужая дата — не карантин:
	// это законный ответ, просто не на этот запрос.
	wantDate, err := time.Parse("2006-01-02", requestedDate)
	if err != nil {
		return outcome, newStagedFileError("response_date_mismatch", fmt.Errorf("invalid requested date %q: %w", requestedDate, err))
	}
	foreignDate, foreignRows, err := parser.ForeignDates(localPath, wantDate.Format("02.01.2006"))
	if err != nil {
		return outcome, quarantine("file_parse_error", fmt.Errorf("failed to read response dates: %w", err))
	}
	if foreignRows > 0 {
		logger.WarnContext(ctx, "Response contains rows for another date, file is not loaded",
			"file", filename,
			"remote_path", remotePath,
			"requested_date", requestedDate,
			"foreign_date", foreignDate,
			"foreign_rows", foreignRows,
			"event", "response_date_mismatch",
		)
		return outcome, newStagedFileError("response_date_mismatch", fmt.Errorf("%d rows have date %q, requested %s", foreignRows, foreignDate, requestedDate))
	}

	dbState, err := loader.GetFileLoadState(ctx, logicalKey)
	if err != nil {
		return outcome, newStagedFileError("file_state_load_error", fmt.Errorf("failed to load durable file state: %w", err))
	}
	if dbState != nil && dbState.ContentHash == contentHash {
		logger.InfoContext(ctx, "File content already loaded previously, finalizing FTP state without reload",
			"file", filename,
			"remote_path", remotePath,
			"event", "file_duplicate_finalize",
		)
		if err := finalizeFile(ctx, ftpClient, remotePath, logger); err != nil {
			return outcome, newStagedFileError("file_finalize_error", err)
		}
		// Отметка для плановой задачи, ждущей эту папку: дата подтверждена этим запуском.
		if err := loader.TouchFileLoadState(ctx, logicalKey); err != nil {
			logger.WarnContext(ctx, "Failed to mark unchanged file as confirmed",
				"file", filename,
				"error", err.Error(),
				"event", "file_state_touch_failed",
			)
		}
		outcome.Recovered = true
		return outcome, nil
	}

	// Парсим файл
	transactions, header, err := parser.ParseFile(localPath, sourceFolder)
	if err != nil {
		return outcome, quarantine("file_parse_error", fmt.Errorf("failed to parse file: %w", err))
	}

	// Выводим информацию о заголовке файла
	logger.DebugContext(ctx, "File header",
		"file", filename,
		"processed", header.Processed,
		"db_id", header.DBID,
		"report_number", header.ReportNum,
		"event", "file_header",
	)

	// Проверяем, обработан ли файл уже
	if header.Processed {
		logger.InfoContext(ctx, "File is already marked as processed in header, finalizing FTP state",
			"file", filename,
			"event", "file_already_processed",
		)
		if err := finalizeFile(ctx, ftpClient, remotePath, logger); err != nil {
			return outcome, newStagedFileError("file_finalize_error", err)
		}
		outcome.Recovered = true
		return outcome, nil
	}

	transactionCount := transactions.Count()
	logger.InfoContext(ctx, "Found transactions in file",
		"file", filename,
		"transaction_count", transactionCount,
		"event", "transactions_found",
	)
	// Одна шапка — день без продаж (решение владельца). Передача уже подтверждена
	// FTP, размер сверен, чужих дат нет: файл грузится как пустой и закрывает дату.
	if transactionCount == 0 {
		outcome.Empty = true
		logger.InfoContext(ctx, "Response has only a header, the date is closed as a day without sales",
			"file", filename,
			"source_folder", sourceFolder,
			"requested_date", requestedDate,
			"event", "response_empty_day",
		)
	}

	// Манифест в состоянии копит все id, когда-либо загруженные этим файлом:
	// stale_rows_kept показывает все строки в БД, которых нет в последней выгрузке.
	manifest := transactions.Manifest()
	var stale map[string][]int64
	if dbState != nil {
		stale = missingIDs(dbState.TransactionManifest, manifest)
		for tableName, ids := range stale {
			manifest[tableName] = append(manifest[tableName], ids...)
		}
	}

	loadCtx, loadCancel := context.WithTimeout(ctx, cfg.EffectivePipelineLoadTimeout())
	defer loadCancel()
	durableState := &models.FileLoadState{
		LogicalKey:          logicalKey,
		RemotePath:          remotePath,
		RequestedDate:       requestedDate,
		SourceFolder:        sourceFolder,
		ContentHash:         contentHash,
		TransactionManifest: manifest,
	}
	if err := loader.LoadFileDataWithState(loadCtx, durableState, transactions); err != nil {
		if errors.Is(err, repository.ErrTxIDDateCollision) {
			// Карантин файла, а не остановка папки: остальные файлы и даты грузятся дальше.
			return outcome, quarantine("tx_id_date_collision", err)
		}
		return outcome, newStagedFileError("file_load_error", fmt.Errorf("failed to load data: %w", err))
	}
	logger.InfoContext(ctx, "Successfully loaded transactions into database",
		"transaction_count", transactionCount,
		"event", "transactions_loaded",
	)
	for tableName, ids := range stale {
		logger.WarnContext(ctx, "Rows missing from reloaded file are kept in the database",
			"source_folder", sourceFolder,
			"requested_date", requestedDate,
			"table", tableName,
			"stale_rows", len(ids),
			"stale_ids", ids,
			"event", "stale_rows_kept",
		)
	}
	outcome.LoadedTransactions = transactionCount
	outcome.TransactionDetails = transactions.Details()

	// Отмечаем файл как обработанный только после успешной загрузки.
	// Если это не удастся, следующий запуск увидит тот же content_hash в
	// etl_file_load_state и только финализирует FTP.
	if err := finalizeFile(ctx, ftpClient, remotePath, logger); err != nil {
		return outcome, newStagedFileError("file_finalize_error", err)
	}

	return outcome, nil
}

// missingIDs возвращает по таблицам id из previous, которых нет в current.
func missingIDs(previous, current map[string][]int64) map[string][]int64 {
	missing := make(map[string][]int64)
	for tableName, oldIDs := range previous {
		present := make(map[int64]bool, len(current[tableName]))
		for _, id := range current[tableName] {
			present[id] = true
		}
		for _, id := range oldIDs {
			if !present[id] {
				missing[tableName] = append(missing[tableName], id)
			}
		}
	}
	return missing
}

// checkRemoteSizeUnchanged сверяет размер файла на FTP с размером скачанной копии.
func checkRemoteSizeUnchanged(ftpClient ftp.FTPClient, responsePath, filename string, localSize int64) error {
	entries, err := ftpClient.ListFiles(responsePath)
	if err != nil {
		return fmt.Errorf("failed to list response folder after download: %w", err)
	}
	for _, entry := range entries {
		if entry.Name == filename {
			if int64(entry.Size) != localSize {
				return fmt.Errorf("remote size %d differs from downloaded %d", entry.Size, localSize)
			}
			return nil
		}
	}
	return fmt.Errorf("%s disappeared from %s after download", filename, responsePath)
}

// removeFile удаляет файл, игнорируя ошибки
func removeFile(path string) error {
	return os.Remove(path)
}

// waitForResponseFiles опрашивает папку ответов каждые pollInterval, но не дольше maxWait.
// Возвращается, как только набор необработанных файлов непуст и не изменился
// (имена и размеры) между двумя опросами подряд — то есть касса дописала ответ.
// Если за maxWait файлы есть, но набор так и не стабилизировался, возвращает
// errResponseNotStable: недописанный ответ не грузим. maxWait=0 — один опрос,
// его результат считаем стабильным.
func waitForResponseFiles(ctx context.Context, ftpClient ftp.FTPClient, responsePath string, maxWait, pollInterval time.Duration) ([]*ftplib.Entry, []*ftplib.Entry, int, error) {
	deadline := time.Now().Add(maxWait)
	previous := ""
	havePrevious := false
	for {
		allFiles, responseFiles, skipped, err := listProcessableResponseFiles(ftpClient, responsePath)
		if err != nil {
			return nil, nil, 0, err
		}

		current := responseFilesSignature(responseFiles)
		if len(responseFiles) > 0 && havePrevious && current == previous {
			return allFiles, responseFiles, skipped, nil
		}
		previous, havePrevious = current, true

		remaining := time.Until(deadline)
		if remaining <= 0 {
			if len(responseFiles) > 0 && maxWait > 0 {
				return allFiles, responseFiles, skipped, errResponseNotStable
			}
			return allFiles, responseFiles, skipped, nil
		}

		timer := time.NewTimer(min(pollInterval, remaining))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, nil, 0, ctx.Err()
		case <-timer.C:
		}
	}
}

var errResponseNotStable = errors.New("response files still changing at wait deadline")

func responseFilesSignature(files []*ftplib.Entry) string {
	parts := make([]string, 0, len(files))
	for _, file := range files {
		parts = append(parts, fmt.Sprintf("%s:%d", file.Name, file.Size))
	}
	sort.Strings(parts)
	return strings.Join(parts, "|")
}

func finalizeResult(result *PipelineResult) {
	result.EndTime = time.Now()
	result.Duration = result.EndTime.Sub(result.StartTime).String()
	if result.Status == "" {
		result.Status = PipelineStatusFailed
	}
	result.Success = result.Status == PipelineStatusCompleted
}

type issueCollector struct {
	breakdown map[string]int
	samples   []PipelineIssueSample
}

func newIssueCollector() *issueCollector {
	return &issueCollector{breakdown: make(map[string]int)}
}

func (c *issueCollector) Merge(stats *ProcessingStats) {
	if stats == nil {
		return
	}
	for stage, count := range stats.ErrorBreakdown {
		c.breakdown[stage] += count
	}
	for _, sample := range stats.ErrorSamples {
		if len(c.samples) >= maxErrorSamples {
			break
		}
		c.samples = append(c.samples, sample)
	}
}

func (c *issueCollector) Total() int {
	total := 0
	for _, count := range c.breakdown {
		total += count
	}
	return total
}

func (c *issueCollector) CloneBreakdown() map[string]int {
	if len(c.breakdown) == 0 {
		return nil
	}
	cloned := make(map[string]int, len(c.breakdown))
	maps.Copy(cloned, c.breakdown)
	return cloned
}

func (c *issueCollector) CloneSamples() []PipelineIssueSample {
	if len(c.samples) == 0 {
		return nil
	}
	cloned := make([]PipelineIssueSample, len(c.samples))
	copy(cloned, c.samples)
	return cloned
}

func (c *issueCollector) Summary() string {
	if c.Total() == 0 {
		return ""
	}
	if len(c.samples) == 0 {
		return fmt.Sprintf("ETL completed partially with %d errors", c.Total())
	}
	return fmt.Sprintf("ETL completed partially with %d errors; first issue at %s: %s", c.Total(), c.samples[0].Stage, c.samples[0].Error)
}
