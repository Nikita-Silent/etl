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
	return listsDownloaded(&ftpclient.MockClient{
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
	})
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

	_, err := processFile(context.Background(), ftp, env.loader, &models.Config{LocalDir: t.TempDir()}, "response.txt", env.folder, "2024-12-01", logger)
	if stageForFileError(err) != "file_finalize_error" {
		t.Fatalf("first run err = %v, want file_finalize_error", err)
	}
	if got := env.count(t, "tx_item_registration_1_11"); got != 2 {
		t.Fatalf("rows after first run = %d, want 2 (committed before FTP failure)", got)
	}

	markErr = nil
	outcome, err := processFile(context.Background(), ftp, env.loader, &models.Config{LocalDir: t.TempDir()}, "response.txt", env.folder, "2024-12-01", logger)
	if err != nil {
		t.Fatalf("recovery run: %v", err)
	}
	if !outcome.Recovered || outcome.LoadedTransactions != 0 {
		t.Fatalf("recovery outcome = %+v, want recovered without reload", outcome)
	}
	if markCalls != 2 {
		t.Fatalf("mark calls = %d, want 2", markCalls)
	}
	if got := env.count(t, "tx_item_registration_1_11"); got != 2 {
		t.Fatalf("rows after recovery = %d, want 2", got)
	}
}

// Касса переотгрузила файл за ту же дату без части строк: ничего не удаляется,
// оставшиеся строки обновляются. Ответ за другую дату отклоняется до загрузки.
func TestIntegration_ReuploadKeepsMissingRows(t *testing.T) {
	env := newLifecycleEnv(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	original := sampleResponse(t)
	var markErr error
	markCalls := 0
	content := original
	ftp := ftpServing(&content, &markErr, &markCalls)
	cfg := &models.Config{LocalDir: t.TempDir()}

	if _, err := processFile(context.Background(), ftp, env.loader, cfg, "response.txt", env.folder, "2024-12-01", logger); err != nil {
		t.Fatalf("initial load: %v", err)
	}
	if got := env.count(t, "tx_item_registration_1_11"); got != 2 {
		t.Fatalf("initial rows = %d, want 2", got)
	}

	// Повторная выгрузка без одной регистрации товара (id 6) и одного открытия документа (id 2).
	var shorter []string
	for _, line := range strings.Split(string(original), "\n") {
		if strings.HasPrefix(line, "6;") || strings.HasPrefix(line, "2;") {
			continue
		}
		shorter = append(shorter, line)
	}
	content = []byte(strings.Join(shorter, "\n"))

	outcome, err := processFile(context.Background(), ftp, env.loader, cfg, "response.txt", env.folder, "2024-12-01", logger)
	if err != nil {
		t.Fatalf("reupload: %v", err)
	}
	if outcome.Recovered || outcome.LoadedTransactions != 23 {
		t.Fatalf("reupload outcome = %+v, want fresh load of 23 rows", outcome)
	}
	if got := env.count(t, "tx_item_registration_1_11"); got != 2 {
		t.Fatalf("item registrations after reupload = %d, want 2 (nothing deleted)", got)
	}
	if got := env.count(t, "tx_document_open_42"); got != 2 {
		t.Fatalf("document opens after reupload = %d, want 2 (nothing deleted)", got)
	}

	// Тот же ответ, запрошенный под другой датой, не грузится.
	if _, err := processFile(context.Background(), ftp, env.loader, cfg, "response.txt", env.folder, "2024-12-02", logger); stageForFileError(err) != "response_date_mismatch" {
		t.Fatalf("load for another date: err = %v, want response_date_mismatch", err)
	}

	// Повтор из одной шапки — пустой день: загружается без ошибки и тоже ничего не удаляет.
	content = []byte("#\n1\n7\n")
	outcome, err = processFile(context.Background(), ftp, env.loader, cfg, "response.txt", env.folder, "2024-12-01", logger)
	if err != nil || !outcome.Empty {
		t.Fatalf("header-only reupload: outcome = %+v, err = %v; want empty day", outcome, err)
	}
	if got := env.count(t, "tx_item_registration_1_11"); got != 2 {
		t.Fatalf("item registrations after header-only reupload = %d, want 2", got)
	}
}

// Те же id той же папки пришли за другую дату (например, после сброса БД кассы):
// файл уходит в карантин целиком, строки первой даты не затираются.
func TestIntegration_DateCollisionQuarantinesFile(t *testing.T) {
	env := newLifecycleEnv(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	var markErr error
	markCalls := 0
	content := sampleResponse(t)
	ftp := ftpServing(&content, &markErr, &markCalls)
	cfg := &models.Config{LocalDir: t.TempDir()}

	if _, err := processFile(context.Background(), ftp, env.loader, cfg, "response.txt", env.folder, "2024-12-01", logger); err != nil {
		t.Fatalf("initial load: %v", err)
	}
	content = []byte(strings.ReplaceAll(string(content), ";01.12.2024;", ";02.12.2024;"))

	_, err := processFile(context.Background(), ftp, env.loader, cfg, "response.txt", env.folder, "2024-12-02", logger)
	if stageForFileError(err) != "tx_id_date_collision" {
		t.Fatalf("colliding load: err = %v, want tx_id_date_collision", err)
	}
	var moved int
	if err := env.pool.QueryRow(context.Background(),
		"SELECT COUNT(*) FROM tx_item_registration_1_11 WHERE source_folder = $1 AND transaction_date <> '2024-12-01'", env.source).Scan(&moved); err != nil {
		t.Fatalf("query rows: %v", err)
	}
	if moved != 0 || env.count(t, "tx_item_registration_1_11") != 2 {
		t.Fatalf("rows of 2024-12-01 changed: %d moved", moved)
	}
	if _, err := processFile(context.Background(), ftp, env.loader, cfg, "response.txt", env.folder, "2024-12-02", logger); stageForFileError(err) != "file_quarantined" {
		t.Fatalf("second colliding load: err = %v, want file_quarantined", err)
	}
}
