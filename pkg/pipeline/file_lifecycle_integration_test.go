//go:build integration

package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/user/go-frontol-loader/pkg/db"
	ftpclient "github.com/user/go-frontol-loader/pkg/ftp"
	"github.com/user/go-frontol-loader/pkg/migrate"
	"github.com/user/go-frontol-loader/pkg/models"
	"github.com/user/go-frontol-loader/pkg/repository"
)

// lifecycleEnv — реальный PostgreSQL + реальный repository.Loader, FTP замокан.
type lifecycleEnv struct {
	pool   *db.Pool
	loader *repository.Loader
	folder models.KassaFolder
	source string
}

func newLifecycleEnv(t *testing.T) *lifecycleEnv {
	t.Helper()
	cfg := integrationDBConfig(t)

	migrator, err := migrate.NewMigrator(cfg)
	if err != nil {
		t.Fatalf("create migrator: %v", err)
	}
	if err := migrator.Up(); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	_ = migrator.Close()

	pool, err := db.NewPool(cfg)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)

	// Уникальная папка кассы, чтобы тесты не пересекались по данным.
	kassa := fmt.Sprintf("IT%d", time.Now().UnixNano())
	env := &lifecycleEnv{
		pool:   pool,
		loader: repository.NewLoader(pool),
		folder: models.KassaFolder{KassaCode: kassa, FolderName: "F", ResponsePath: "/response/" + kassa + "/F"},
		source: kassa + "/F",
	}
	t.Cleanup(func() {
		ctx := context.Background()
		for table := range models.TxSchemas {
			_, _ = pool.Exec(ctx, "DELETE FROM "+table+" WHERE source_folder = $1", env.source)
		}
		_, _ = pool.Exec(ctx, "DELETE FROM etl_file_load_state WHERE source_folder = $1", env.source)
		_, _ = pool.Exec(ctx, "DELETE FROM etl_file_parse_failures WHERE source_folder = $1", env.source)
	})
	return env
}

func (e *lifecycleEnv) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), "SELECT COUNT(*) FROM "+table+" WHERE source_folder = $1", e.source).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func sampleResponse(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(findRepoRoot(t), "data", "response.txt"))
	if err != nil {
		t.Fatalf("read sample: %v", err)
	}
	return data
}

func ftpServing(content *[]byte, markErr *error, markCalls *int) *ftpclient.MockClient {
	return &ftpclient.MockClient{
		DownloadFileFunc: func(remotePath, localPath string) error {
			if err := os.MkdirAll(filepath.Dir(localPath), 0750); err != nil {
				return err
			}
			return os.WriteFile(localPath, *content, 0600)
		},
		MarkFileAsProcessedFunc: func(remotePath string) error {
			*markCalls++
			return *markErr
		},
	}
}

// Коммит в БД прошел, а пометка файла на FTP упала (процесс мог и упасть).
// Следующий запуск — с новым LOCAL_DIR, как после рестарта контейнера —
// не загружает файл повторно, а только финализирует FTP.
func TestIntegration_RecoversCommitBeforeFTPFinalize(t *testing.T) {
	env := newLifecycleEnv(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	content := sampleResponse(t)
	markErr := errors.New("rename failed")
	markCalls := 0
	ftp := ftpServing(&content, &markErr, &markCalls)

	_, err := processFile(context.Background(), ftp, env.loader, &models.Config{LocalDir: t.TempDir()}, "response.txt", env.folder, "2025-12-28", logger)
	if stageForFileError(err) != "file_finalize_error" {
		t.Fatalf("first run err = %v, want file_finalize_error", err)
	}
	if got := env.count(t, "tx_item_registration_1_11"); got != 144 {
		t.Fatalf("rows after first run = %d, want 144 (committed before FTP failure)", got)
	}

	markErr = nil
	outcome, err := processFile(context.Background(), ftp, env.loader, &models.Config{LocalDir: t.TempDir()}, "response.txt", env.folder, "2025-12-28", logger)
	if err != nil {
		t.Fatalf("recovery run: %v", err)
	}
	if !outcome.Recovered || outcome.LoadedTransactions != 0 {
		t.Fatalf("recovery outcome = %+v, want recovered without reload", outcome)
	}
	if markCalls != 2 {
		t.Fatalf("mark calls = %d, want 2", markCalls)
	}
	if got := env.count(t, "tx_item_registration_1_11"); got != 144 {
		t.Fatalf("rows after recovery = %d, want 144", got)
	}
}

// Касса переотгрузила тот же файл за ту же дату с исправлением: строки, которых
// больше нет в файле, удаляются, остальные обновляются.
func TestIntegration_ReconcilesCorrectedReupload(t *testing.T) {
	env := newLifecycleEnv(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	original := sampleResponse(t)
	var markErr error
	markCalls := 0
	content := original
	ftp := ftpServing(&content, &markErr, &markCalls)
	cfg := &models.Config{LocalDir: t.TempDir()}

	if _, err := processFile(context.Background(), ftp, env.loader, cfg, "response.txt", env.folder, "2025-12-28", logger); err != nil {
		t.Fatalf("initial load: %v", err)
	}
	if got := env.count(t, "tx_item_registration_1_11"); got != 144 {
		t.Fatalf("initial rows = %d, want 144", got)
	}

	// Исправленная выгрузка: без одной регистрации товара (733691) и одного открытия документа (733685).
	var corrected []string
	for _, line := range strings.Split(string(original), "\n") {
		if strings.HasPrefix(line, "733691;") || strings.HasPrefix(line, "733685;") {
			continue
		}
		corrected = append(corrected, line)
	}
	content = []byte(strings.Join(corrected, "\n"))

	outcome, err := processFile(context.Background(), ftp, env.loader, cfg, "response.txt", env.folder, "2025-12-28", logger)
	if err != nil {
		t.Fatalf("corrected reupload: %v", err)
	}
	if outcome.Recovered || outcome.LoadedTransactions != 1344 {
		t.Fatalf("reupload outcome = %+v, want fresh load of 1344 rows", outcome)
	}
	if got := env.count(t, "tx_item_registration_1_11"); got != 143 {
		t.Fatalf("item registrations after reupload = %d, want 143", got)
	}
	if got := env.count(t, "tx_document_open_42"); got != 81 {
		t.Fatalf("document opens after reupload = %d, want 81", got)
	}
	var stale int
	if err := env.pool.QueryRow(context.Background(),
		"SELECT COUNT(*) FROM tx_item_registration_1_11 WHERE source_folder = $1 AND transaction_id_unique = 733691", env.source).Scan(&stale); err != nil {
		t.Fatalf("query stale row: %v", err)
	}
	if stale != 0 {
		t.Fatal("stale row 733691 must be deleted after corrected reupload")
	}

	// Другая дата не трогает данные первой.
	if _, err := processFile(context.Background(), ftp, env.loader, cfg, "response.txt", env.folder, "2025-12-29", logger); err != nil {
		t.Fatalf("load for another date: %v", err)
	}
	if got := env.count(t, "tx_item_registration_1_11"); got != 143 {
		t.Fatalf("rows after loading another date = %d, want 143", got)
	}
}
