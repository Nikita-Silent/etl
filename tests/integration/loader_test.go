//go:build integration

package integration

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/user/go-frontol-loader/pkg/db"
	"github.com/user/go-frontol-loader/pkg/migrate"
	"github.com/user/go-frontol-loader/pkg/models"
	"github.com/user/go-frontol-loader/pkg/parser"
	"github.com/user/go-frontol-loader/pkg/repository"
)

// TestLoaderWithDatabase tests Loader with real database
func TestLoaderWithDatabase(t *testing.T) {
	if os.Getenv("SKIP_INTEGRATION_TESTS") == "true" {
		t.Skip("Skipping integration test")
	}

	cfg := getTestDBConfig()
	if cfg.DBPassword == "" {
		t.Skip("Skipping test - database password not set")
	}

	pool, err := db.NewPool(cfg)
	if err != nil {
		t.Fatalf("Failed to connect to database: %v", err)
	}
	defer pool.Close()

	migrator, err := migrate.NewMigrator(cfg)
	if err != nil {
		t.Fatalf("create migrator: %v", err)
	}
	if err := migrator.Up(); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	_ = migrator.Close()

	loader := repository.NewLoader(pool)
	ctx := context.Background()

	// Обезличенный пример выгрузки Frontol: разбор и загрузка всех типов транзакций в PostgreSQL.
	sourceFolder := fmt.Sprintf("IT/%d", time.Now().UnixNano())
	t.Cleanup(func() {
		for _, table := range models.ClearableTables() {
			if _, ok := models.TxSchemas[table]; ok {
				_, _ = pool.Exec(context.Background(), "DELETE FROM "+table+" WHERE source_folder = $1", sourceFolder)
			}
		}
	})

	transactions, _, err := parser.ParseFile(filepath.Join("..", "..", "data", "response.txt"), sourceFolder)
	if err != nil {
		t.Fatalf("ParseFile(): %v", err)
	}
	if err := loader.LoadFileData(ctx, transactions); err != nil {
		t.Fatalf("LoadFileData(): %v", err)
	}

	total := 0
	for _, detail := range transactions.Details() {
		var count int
		if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM "+detail.TableName+" WHERE source_folder = $1", sourceFolder).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", detail.TableName, err)
		}
		if count != detail.Count {
			t.Errorf("%s rows = %d, want %d", detail.TableName, count, detail.Count)
		}
		total += count
	}
	if total != 25 {
		t.Fatalf("loaded rows = %d, want 25", total)
	}

	// Повторная загрузка идемпотентна (upsert по transaction_id_unique, source_folder).
	if err := loader.LoadFileData(ctx, transactions); err != nil {
		t.Fatalf("second LoadFileData(): %v", err)
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM tx_item_registration_1_11 WHERE source_folder = $1", sourceFolder).Scan(&count); err != nil {
		t.Fatalf("count after reload: %v", err)
	}
	if count != len(transactions["tx_item_registration_1_11"]) {
		t.Fatalf("rows after reload = %d, want %d", count, len(transactions["tx_item_registration_1_11"]))
	}
}

// TestLoaderPrintStatistics tests PrintStatistics with real database
func TestLoaderPrintStatistics(t *testing.T) {
	if os.Getenv("SKIP_INTEGRATION_TESTS") == "true" {
		t.Skip("Skipping integration test")
	}

	cfg := getTestDBConfig()
	if cfg.DBPassword == "" {
		t.Skip("Skipping test - database password not set")
	}

	pool, err := db.NewPool(cfg)
	if err != nil {
		t.Fatalf("Failed to connect to database: %v", err)
	}
	defer pool.Close()

	loader := repository.NewLoader(pool)
	ctx := context.Background()

	transactions := models.ParsedTransactions{
		"tx_item_registration_1_11": {models.TxItemRegistration1_11{TransactionIDUnique: 1, SourceFolder: "test"}},
	}

	// Should not panic
	loader.PrintStatistics(ctx, transactions, time.Now())
}
