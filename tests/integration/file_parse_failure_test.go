//go:build integration

package integration

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/user/go-frontol-loader/pkg/db"
	"github.com/user/go-frontol-loader/pkg/migrate"
	"github.com/user/go-frontol-loader/pkg/models"
	"github.com/user/go-frontol-loader/pkg/repository"
)

func TestFileParseFailureQuarantineRoundTrip(t *testing.T) {
	if os.Getenv("SKIP_INTEGRATION_TESTS") == "true" {
		t.Skip("Skipping integration test")
	}
	cfg := getTestDBConfig()
	if cfg.DBPassword == "" {
		t.Skip("Skipping test - database password not set")
	}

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
	defer pool.Close()
	loader := repository.NewLoader(pool)
	ctx := context.Background()

	logicalKey := fmt.Sprintf("/response/IT/broken_%d.txt|2024-12-01", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM etl_file_parse_failures WHERE logical_key = $1`, logicalKey)
	})

	if got, err := loader.GetFileParseFailure(ctx, logicalKey, "hash-a"); err != nil || got != nil {
		t.Fatalf("GetFileParseFailure() before record = %+v, %v; want nil, nil", got, err)
	}

	failure := models.FileParseFailure{
		LogicalKey:    logicalKey,
		ContentHash:   "hash-a",
		RemotePath:    "/response/IT/broken.txt",
		RequestedDate: "2024-12-01",
		SourceFolder:  "IT/IT",
		LastError:     "first error",
	}
	if err := loader.RecordFileParseFailure(ctx, failure); err != nil {
		t.Fatalf("RecordFileParseFailure() #1: %v", err)
	}
	failure.LastError = "second error"
	if err := loader.RecordFileParseFailure(ctx, failure); err != nil {
		t.Fatalf("RecordFileParseFailure() #2: %v", err)
	}

	got, err := loader.GetFileParseFailure(ctx, logicalKey, "hash-a")
	if err != nil {
		t.Fatalf("GetFileParseFailure(): %v", err)
	}
	if got == nil || got.Attempts != 2 || got.LastError != "second error" || got.RequestedDate != "2024-12-01" || got.SourceFolder != "IT/IT" {
		t.Fatalf("GetFileParseFailure() = %+v, want 2 attempts with latest error", got)
	}

	// Исправленная повторная выгрузка (другое содержимое) не в карантине.
	if other, err := loader.GetFileParseFailure(ctx, logicalKey, "hash-b"); err != nil || other != nil {
		t.Fatalf("GetFileParseFailure(other hash) = %+v, %v; want nil, nil", other, err)
	}
}
