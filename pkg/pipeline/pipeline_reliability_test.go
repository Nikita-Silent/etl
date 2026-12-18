package pipeline

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	ftplib "github.com/jlaffaye/ftp"
	ftpclient "github.com/user/go-frontol-loader/pkg/ftp"
	"github.com/user/go-frontol-loader/pkg/models"
	"github.com/user/go-frontol-loader/pkg/repository"
)

type mockFileLoader struct {
	loadFileData          func(context.Context, models.ParsedTransactions) error
	loadFileDataWithState func(context.Context, *models.FileLoadState, models.ParsedTransactions) error
	getFileLoadState      func(context.Context, string) (*models.FileLoadState, error)
	folderLoadedSince     func(ctx context.Context, sourceFolder, date string, since time.Time) (bool, error)
	touched               []string
	// parseFailures — in-memory аналог etl_file_parse_failures
	parseFailures map[string]models.FileParseFailure
}

func (m *mockFileLoader) GetFileParseFailure(ctx context.Context, logicalKey, contentHash string) (*models.FileParseFailure, error) {
	failure, ok := m.parseFailures[logicalKey+"|"+contentHash]
	if !ok {
		return nil, nil
	}
	return &failure, nil
}

func (m *mockFileLoader) RecordFileParseFailure(ctx context.Context, failure models.FileParseFailure) error {
	if m.parseFailures == nil {
		m.parseFailures = make(map[string]models.FileParseFailure)
	}
	key := failure.LogicalKey + "|" + failure.ContentHash
	if existing, ok := m.parseFailures[key]; ok {
		failure.Attempts = existing.Attempts + 1
	} else {
		failure.Attempts = 1
	}
	m.parseFailures[key] = failure
	return nil
}

func (m *mockFileLoader) LoadFileData(ctx context.Context, transactions models.ParsedTransactions) error {
	if m.loadFileData != nil {
		return m.loadFileData(ctx, transactions)
	}
	return nil
}

func (m *mockFileLoader) LoadFileDataWithState(ctx context.Context, fileState *models.FileLoadState, transactions models.ParsedTransactions) error {
	if m.loadFileDataWithState != nil {
		return m.loadFileDataWithState(ctx, fileState, transactions)
	}
	return m.LoadFileData(ctx, transactions)
}

func (m *mockFileLoader) GetFileLoadState(ctx context.Context, logicalKey string) (*models.FileLoadState, error) {
	if m.getFileLoadState != nil {
		return m.getFileLoadState(ctx, logicalKey)
	}
	return nil, nil
}

func (m *mockFileLoader) FolderLoadedSince(ctx context.Context, sourceFolder, date string, since time.Time) (bool, error) {
	if m.folderLoadedSince != nil {
		return m.folderLoadedSince(ctx, sourceFolder, date, since)
	}
	return false, nil
}

func (m *mockFileLoader) TouchFileLoadState(ctx context.Context, logicalKey string) error {
	m.touched = append(m.touched, logicalKey)
	return nil
}

func TestRunWithClientsMarksPartialStatusOnOperationalIssues(t *testing.T) {
	oldProcess := processFilesFromFTPFunc
	defer func() {
		processFilesFromFTPFunc = oldProcess
	}()

	processFilesFromFTPFunc = func(ctx context.Context, ftpClient ftpclient.FTPClient, loader fileLoader, locker folderLocker, cfg *models.Config, date string, logger *slog.Logger) (*ProcessingStats, error) {
		return &ProcessingStats{
			FilesProcessed:     1,
			TransactionsLoaded: 12,
			KassaDetails: []KassaProcessingStats{{
				KassaCode:      "P13",
				FolderName:     "P13",
				SourceFolder:   "P13/P13",
				FilesFound:     2,
				FilesQueued:    1,
				FilesProcessed: 1,
			}},
			ErrorBreakdown: map[string]int{
				"file_process_error": 1,
			},
			ErrorSamples: []PipelineIssueSample{{Stage: "file_process_error", File: "broken.txt", Error: "boom"}},
		}, nil
	}

	ftpMock := &ftpclient.MockClient{}
	listsDownloaded(ftpMock)

	result, err := runWithClients(
		context.Background(),
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		&models.Config{WaitDelayMinutes: time.Millisecond},
		"2026-04-13",
		ftpMock,
		&mockFileLoader{},
		newFolderLockManager(),
		&PipelineResult{StartTime: time.Now(), Date: "2026-04-13", Status: PipelineStatusFailed},
	)
	if err != nil {
		t.Fatalf("runWithClients() unexpected error: %v", err)
	}
	if result.Status != PipelineStatusPartial {
		t.Fatalf("runWithClients() status = %q, want %q", result.Status, PipelineStatusPartial)
	}
	if result.Success {
		t.Fatal("runWithClients() success = true, want false for partial result")
	}
	if result.Errors != 1 {
		t.Fatalf("runWithClients() errors = %d, want %d", result.Errors, 1)
	}
	if result.ErrorBreakdown["file_process_error"] != 1 {
		t.Fatalf("runWithClients() missing file_process_error breakdown: %+v", result.ErrorBreakdown)
	}
	if result.ErrorMessage == "" {
		t.Fatal("runWithClients() error message should summarize partial result")
	}
	if len(result.KassaDetails) != 1 || result.KassaDetails[0].SourceFolder != "P13/P13" {
		t.Fatalf("runWithClients() kassa details = %+v, want propagated stats", result.KassaDetails)
	}
}

// Коммит в БД прошел, а пометка файла на FTP упала: следующий запуск видит тот же
// content_hash в etl_file_load_state и только финализирует FTP, без повторной загрузки.
func TestProcessFileFinalizesAfterMarkFailureWithoutReload(t *testing.T) {
	folder := models.KassaFolder{
		KassaCode:    "P13",
		FolderName:   "P13",
		ResponsePath: "/response/P13",
	}
	samplePath := filepath.Join(findRepoRoot(t), "data", "response.txt")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	loadCalls := 0
	markCalls := 0
	var committed *models.FileLoadState

	ftpMock := &ftpclient.MockClient{
		DownloadFileFunc: func(remotePath, localPath string) error {
			return copyFile(samplePath, localPath)
		},
		MarkFileAsProcessedFunc: func(remotePath string) error {
			markCalls++
			if markCalls == 1 {
				return errors.New("rename failed")
			}
			return nil
		},
	}
	listsDownloaded(ftpMock)

	loader := &mockFileLoader{
		loadFileDataWithState: func(ctx context.Context, fileState *models.FileLoadState, transactions models.ParsedTransactions) error {
			loadCalls++
			committed = fileState
			return nil
		},
		getFileLoadState: func(ctx context.Context, logicalKey string) (*models.FileLoadState, error) {
			return committed, nil
		},
	}

	cfg := &models.Config{LocalDir: t.TempDir()}
	_, err := processFile(context.Background(), ftpMock, loader, cfg, "response.txt", folder, "2024-12-01", logger)
	if err == nil || stageForFileError(err) != "file_finalize_error" {
		t.Fatalf("first processFile() error = %v, want file_finalize_error", err)
	}
	if loadCalls != 1 {
		t.Fatalf("first processFile() load calls = %d, want 1", loadCalls)
	}

	outcome, err := processFile(context.Background(), ftpMock, loader, cfg, "response.txt", folder, "2024-12-01", logger)
	if err != nil {
		t.Fatalf("second processFile() unexpected error: %v", err)
	}
	if loadCalls != 1 {
		t.Fatalf("second processFile() load calls = %d, want still 1", loadCalls)
	}
	if markCalls != 2 {
		t.Fatalf("mark processed calls = %d, want 2", markCalls)
	}
	if !outcome.Recovered || outcome.LoadedTransactions != 0 {
		t.Fatalf("second processFile() outcome = %+v, want recovered without load", outcome)
	}
	if len(loader.touched) != 1 || loader.touched[0] != committed.LogicalKey {
		t.Fatalf("touched = %v, want the unchanged file confirmed once", loader.touched)
	}
}
func TestProcessFileQuarantinesRepeatedParseFailures(t *testing.T) {
	localDir := t.TempDir()
	folder := models.KassaFolder{
		KassaCode:    "P13",
		FolderName:   "P13",
		ResponsePath: "/response/P13",
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	badContent := []byte("1\nDB_TEST\nREPORT_001\nnot-a-number;01.12.2024;10:30:00;1;1;100;1\n")
	downloadCalls := 0
	loadCalls := 0

	ftpMock := &ftpclient.MockClient{
		DownloadFileFunc: func(remotePath, localPath string) error {
			downloadCalls++
			if err := os.MkdirAll(filepath.Dir(localPath), 0750); err != nil {
				return err
			}
			return os.WriteFile(localPath, badContent, 0640)
		},
	}
	listsDownloaded(ftpMock)

	loader := &mockFileLoader{
		loadFileData: func(ctx context.Context, transactions models.ParsedTransactions) error {
			loadCalls++
			return nil
		},
	}

	_, err := processFile(context.Background(), ftpMock, loader, &models.Config{LocalDir: localDir}, "broken.txt", folder, "2024-12-01", logger)
	if err == nil {
		t.Fatal("processFile() expected parse error, got nil")
	}
	if stage := stageForFileError(err); stage != "file_parse_error" {
		t.Fatalf("stageForFileError() = %q, want %q", stage, "file_parse_error")
	}
	if loadCalls != 0 {
		t.Fatalf("processFile() load calls = %d, want 0", loadCalls)
	}

	hash := sha256.Sum256(badContent)
	failure, err := loader.GetFileParseFailure(context.Background(), "/response/P13/broken.txt|2024-12-01", hex.EncodeToString(hash[:]))
	if err != nil {
		t.Fatalf("GetFileParseFailure() unexpected error: %v", err)
	}
	if failure == nil || failure.SourceFolder != "P13/P13" || failure.LastError == "" {
		t.Fatalf("expected parse failure record, got %#v", failure)
	}

	_, err = processFile(context.Background(), ftpMock, loader, &models.Config{LocalDir: localDir}, "broken.txt", folder, "2024-12-01", logger)
	if err == nil {
		t.Fatal("processFile() expected quarantined error on repeated parse failure")
	}
	if stage := stageForFileError(err); stage != "file_quarantined" {
		t.Fatalf("stageForFileError() = %q, want %q", stage, "file_quarantined")
	}
	if downloadCalls != 2 {
		t.Fatalf("download calls = %d, want %d", downloadCalls, 2)
	}
	if loadCalls != 0 {
		t.Fatalf("processFile() load calls after quarantine = %d, want 0", loadCalls)
	}
}

// Опоздавший ответ за другую дату не грузится и не финализируется, даже если
// его хеш совпал с уже загруженным (быстрый путь идёт после сверки даты).
func TestProcessFileRejectsResponseForAnotherDate(t *testing.T) {
	folder := models.KassaFolder{KassaCode: "P13", FolderName: "P13", ResponsePath: "/response/P13"}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	content, err := os.ReadFile(filepath.Join(findRepoRoot(t), "data", "response.txt"))
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(content)
	mixed := append(append([]byte{}, content...), []byte("999;02.12.2024;10:00:00;42;1;1;1\n")...)

	for name, tc := range map[string]struct {
		content []byte
		date    string
		state   *models.FileLoadState
	}{
		"another date":              {content: content, date: "2024-12-02"},
		"another date, hash match":  {content: content, date: "2024-12-02", state: &models.FileLoadState{ContentHash: hex.EncodeToString(hash[:])}},
		"mixed file, requested day": {content: mixed, date: "2024-12-01"},
	} {
		t.Run(name, func(t *testing.T) {
			loads, marks := 0, 0
			ftpMock := &ftpclient.MockClient{
				DownloadFileFunc: func(remotePath, localPath string) error {
					if err := os.MkdirAll(filepath.Dir(localPath), 0750); err != nil {
						return err
					}
					return os.WriteFile(localPath, tc.content, 0640)
				},
				MarkFileAsProcessedFunc: func(remotePath string) error { marks++; return nil },
			}
			listsDownloaded(ftpMock)
			loader := &mockFileLoader{
				getFileLoadState: func(context.Context, string) (*models.FileLoadState, error) { return tc.state, nil },
				loadFileDataWithState: func(context.Context, *models.FileLoadState, models.ParsedTransactions) error {
					loads++
					return nil
				},
			}
			_, err := processFile(context.Background(), ftpMock, loader, &models.Config{LocalDir: t.TempDir()}, "response.txt", folder, tc.date, logger)
			if stageForFileError(err) != "response_date_mismatch" {
				t.Fatalf("processFile() err = %v, want response_date_mismatch", err)
			}
			if loads != 0 || marks != 0 {
				t.Fatalf("loads = %d, marks = %d, want none", loads, marks)
			}
		})
	}
}

// serving отдаёт content как файл ответа и считает пометки processed.
func serving(content []byte, marks *int) *ftpclient.MockClient {
	return listsDownloaded(&ftpclient.MockClient{
		DownloadFileFunc: func(remotePath, localPath string) error {
			if err := os.MkdirAll(filepath.Dir(localPath), 0750); err != nil {
				return err
			}
			return os.WriteFile(localPath, content, 0640)
		},
		MarkFileAsProcessedFunc: func(remotePath string) error { *marks++; return nil },
	})
}

// Перезаливка с меньшим числом строк ничего не удаляет: пропавшие id пишутся в лог
// stale_rows_kept после загрузки и остаются в манифесте состояния, чтобы следующая
// выгрузка (A+B → A → A+C) снова показала B.
func TestProcessFileKeepsRowsMissingFromReupload(t *testing.T) {
	folder := models.KassaFolder{KassaCode: "P13", FolderName: "P13", ResponsePath: "/response/P13"}
	original, err := os.ReadFile(filepath.Join(findRepoRoot(t), "data", "response.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var shorter []byte
	for _, line := range strings.SplitAfter(string(original), "\n") {
		if !strings.HasPrefix(line, "2;") {
			shorter = append(shorter, line...)
		}
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	marks := 0
	var saved *models.FileLoadState
	loader := &mockFileLoader{
		getFileLoadState: func(ctx context.Context, logicalKey string) (*models.FileLoadState, error) {
			return &models.FileLoadState{
				LogicalKey:          logicalKey,
				RequestedDate:       "2024-12-01",
				SourceFolder:        "P13/P13",
				ContentHash:         "old",
				TransactionManifest: map[string][]int64{"tx_document_open_42": {2, 7}},
			}, nil
		},
		loadFileDataWithState: func(ctx context.Context, fileState *models.FileLoadState, transactions models.ParsedTransactions) error {
			saved = fileState
			return nil
		},
	}
	if _, err := processFile(context.Background(), serving(shorter, &marks), loader, &models.Config{LocalDir: t.TempDir()}, "response.txt", folder, "2024-12-01", logger); err != nil {
		t.Fatalf("processFile() unexpected error: %v", err)
	}
	if saved == nil || marks != 1 {
		t.Fatalf("state = %v, marks = %d; want loaded and finalized", saved, marks)
	}
	if !slices.Contains(saved.TransactionManifest["tx_document_open_42"], 2) {
		t.Fatalf("manifest %v lost stale id 2", saved.TransactionManifest["tx_document_open_42"])
	}
	if !strings.Contains(logs.String(), `"event":"stale_rows_kept"`) || !strings.Contains(logs.String(), `"stale_ids":[2,7]`) {
		t.Fatalf("stale_rows_kept for ids 2, 7 not logged: %s", logs.String())
	}
}

// Полный ответ из одной шапки — день без продаж: состояние сохраняется,
// файл финализируется, дата закрывается.
func TestProcessFileHeaderOnlyIsEmptyDay(t *testing.T) {
	folder := models.KassaFolder{KassaCode: "P13", FolderName: "P13", ResponsePath: "/response/P13"}
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	marks := 0
	var saved *models.FileLoadState
	loader := &mockFileLoader{
		loadFileDataWithState: func(_ context.Context, state *models.FileLoadState, _ models.ParsedTransactions) error {
			saved = state
			return nil
		},
	}
	outcome, err := processFile(context.Background(), serving([]byte("#\n1\n7\n"), &marks), loader, &models.Config{LocalDir: t.TempDir()}, "response.txt", folder, "2024-12-01", logger)
	if err != nil || !outcome.Empty || outcome.LoadedTransactions != 0 {
		t.Fatalf("outcome = %+v, err = %v; want empty day without error", outcome, err)
	}
	if saved == nil || saved.RequestedDate != "2024-12-01" || marks != 1 {
		t.Fatalf("state = %v, marks = %d; want state saved and file finalized", saved, marks)
	}
	if !strings.Contains(logs.String(), `"event":"response_empty_day"`) {
		t.Fatalf("response_empty_day not logged: %s", logs.String())
	}
}

// Обрезанная шапка — не пустой день, а ошибка разбора.
func TestProcessFileTruncatedHeaderIsNotEmptyDay(t *testing.T) {
	folder := models.KassaFolder{KassaCode: "P13", FolderName: "P13", ResponsePath: "/response/P13"}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	marks, loads := 0, 0
	loader := &mockFileLoader{
		loadFileDataWithState: func(context.Context, *models.FileLoadState, models.ParsedTransactions) error { loads++; return nil },
	}
	_, err := processFile(context.Background(), serving([]byte("#\n1\n"), &marks), loader, &models.Config{LocalDir: t.TempDir()}, "response.txt", folder, "2024-12-01", logger)
	if err == nil || loads != 0 || marks != 0 {
		t.Fatalf("err = %v, loads = %d, marks = %d; want error without load or finalize", err, loads, marks)
	}
}

// Касса дописала файл после стабильного снимка: размер на FTP после скачивания
// не совпал со скачанным — ответ не грузится.
func TestProcessFileRejectsFileChangedAfterDownload(t *testing.T) {
	folder := models.KassaFolder{KassaCode: "P13", FolderName: "P13", ResponsePath: "/response/P13"}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	samplePath := filepath.Join(findRepoRoot(t), "data", "response.txt")
	loads := 0
	ftpMock := &ftpclient.MockClient{
		DownloadFileFunc: func(remotePath, localPath string) error { return copyFile(samplePath, localPath) },
		ListFilesFunc: func(string) ([]*ftplib.Entry, error) {
			return []*ftplib.Entry{{Name: "response.txt", Type: ftplib.EntryTypeFile, Size: 1 << 20}}, nil
		},
	}
	loader := &mockFileLoader{
		loadFileDataWithState: func(context.Context, *models.FileLoadState, models.ParsedTransactions) error { loads++; return nil },
	}
	_, err := processFile(context.Background(), ftpMock, loader, &models.Config{LocalDir: t.TempDir()}, "response.txt", folder, "2024-12-01", logger)
	if stageForFileError(err) != "response_not_stable" || loads != 0 {
		t.Fatalf("err = %v, loads = %d; want response_not_stable without load", err, loads)
	}
}

// Строка без корректной даты — ошибка формата: файл в карантин, а не response_date_mismatch.
func TestProcessFileQuarantinesRowWithoutDate(t *testing.T) {
	folder := models.KassaFolder{KassaCode: "P13", FolderName: "P13", ResponsePath: "/response/P13"}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	marks := 0
	ftpMock := serving([]byte("#\n1\n7\n5;garbage\n"), &marks)
	loader := &mockFileLoader{}
	cfg := &models.Config{LocalDir: t.TempDir()}
	if _, err := processFile(context.Background(), ftpMock, loader, cfg, "response.txt", folder, "2024-12-01", logger); stageForFileError(err) != "file_parse_error" {
		t.Fatalf("first run err = %v, want file_parse_error", err)
	}
	if _, err := processFile(context.Background(), ftpMock, loader, cfg, "response.txt", folder, "2024-12-01", logger); stageForFileError(err) != "file_quarantined" {
		t.Fatalf("second run err = %v, want file_quarantined", err)
	}
}

// Совпадение id с уже загруженной строкой другой даты: файл в карантин, папка работает дальше.
func TestProcessFileQuarantinesDateCollision(t *testing.T) {
	folder := models.KassaFolder{KassaCode: "P13", FolderName: "P13", ResponsePath: "/response/P13"}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	samplePath := filepath.Join(findRepoRoot(t), "data", "response.txt")
	loads := 0
	ftpMock := &ftpclient.MockClient{
		DownloadFileFunc: func(remotePath, localPath string) error { return copyFile(samplePath, localPath) },
	}
	listsDownloaded(ftpMock)
	loader := &mockFileLoader{
		loadFileDataWithState: func(context.Context, *models.FileLoadState, models.ParsedTransactions) error {
			loads++
			return fmt.Errorf("%w: tx_document_open_42 id 2 already loaded for 2024-11-30", repository.ErrTxIDDateCollision)
		},
	}
	cfg := &models.Config{LocalDir: t.TempDir()}
	if _, err := processFile(context.Background(), ftpMock, loader, cfg, "response.txt", folder, "2024-12-01", logger); stageForFileError(err) != "tx_id_date_collision" {
		t.Fatalf("first run err = %v, want tx_id_date_collision", err)
	}
	if _, err := processFile(context.Background(), ftpMock, loader, cfg, "response.txt", folder, "2024-12-01", logger); stageForFileError(err) != "file_quarantined" {
		t.Fatalf("second run err = %v, want file_quarantined", err)
	}
	if loads != 1 {
		t.Fatalf("loads = %d, want 1", loads)
	}
}

// Карантин хранится в БД, а не в LOCAL_DIR: новый LOCAL_DIR (перезапуск
// контейнера) не снимает карантин.
func TestProcessFileQuarantineSurvivesLocalDirReset(t *testing.T) {
	folder := models.KassaFolder{KassaCode: "P13", FolderName: "P13", ResponsePath: "/response/P13"}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	badContent := []byte("1\nDB_TEST\nREPORT_001\nnot-a-number;01.12.2024;10:30:00;1;1;100;1\n")
	ftpMock := &ftpclient.MockClient{
		DownloadFileFunc: func(remotePath, localPath string) error {
			if err := os.MkdirAll(filepath.Dir(localPath), 0750); err != nil {
				return err
			}
			return os.WriteFile(localPath, badContent, 0640)
		},
	}
	listsDownloaded(ftpMock)
	loader := &mockFileLoader{}

	firstDir := t.TempDir()
	if _, err := processFile(context.Background(), ftpMock, loader, &models.Config{LocalDir: firstDir}, "broken.txt", folder, "2024-12-01", logger); stageForFileError(err) != "file_parse_error" {
		t.Fatalf("first run err = %v, want file_parse_error", err)
	}
	if _, err := os.Stat(filepath.Join(firstDir, ".etl-state")); !os.IsNotExist(err) {
		t.Fatalf("local lifecycle state must not be written, stat err = %v", err)
	}
	if _, err := processFile(context.Background(), ftpMock, loader, &models.Config{LocalDir: t.TempDir()}, "broken.txt", folder, "2024-12-01", logger); stageForFileError(err) != "file_quarantined" {
		t.Fatalf("run with fresh LOCAL_DIR err = %v, want file_quarantined", err)
	}
}

// listsDownloaded: ListFiles мока отдаёт последний скачанный файл с его фактическим
// размером, как FTP после завершённой записи кассой.
func listsDownloaded(m *ftpclient.MockClient) *ftpclient.MockClient {
	var entries []*ftplib.Entry
	download := m.DownloadFileFunc
	m.DownloadFileFunc = func(remotePath, localPath string) error {
		if err := download(remotePath, localPath); err != nil {
			return err
		}
		info, err := os.Stat(localPath)
		if err != nil {
			return err
		}
		entries = []*ftplib.Entry{{Name: filepath.Base(remotePath), Type: ftplib.EntryTypeFile, Size: uint64(info.Size())}}
		return nil
	}
	m.ListFilesFunc = func(string) ([]*ftplib.Entry, error) { return entries, nil }
	return m
}

func copyFile(src string, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0750); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0640)
}

func findRepoRoot(t *testing.T) string {
	t.Helper()

	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}

	dir := wd
	for range 6 {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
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

var _ fileLoader = (*mockFileLoader)(nil)
var _ ftpclient.FTPClient = (*ftpclient.MockClient)(nil)
var _ = ftplib.Entry{}
