//go:build integration

package pipeline

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/user/go-frontol-loader/pkg/db"
	"github.com/user/go-frontol-loader/pkg/models"
)

func integrationDBConfig(t *testing.T) *models.Config {
	t.Helper()
	if os.Getenv("SKIP_INTEGRATION_TESTS") == "true" {
		t.Skip("Skipping integration test")
	}
	getenv := func(key, def string) string {
		if v := os.Getenv(key); v != "" {
			return v
		}
		return def
	}
	port, err := strconv.Atoi(getenv("TEST_DB_PORT", "5433"))
	if err != nil {
		t.Fatalf("TEST_DB_PORT: %v", err)
	}
	return &models.Config{
		DBHost:     getenv("TEST_DB_HOST", "localhost"),
		DBPort:     port,
		DBUser:     getenv("TEST_DB_USER", "frontol_user"),
		DBPassword: getenv("TEST_DB_PASSWORD", "test_password"),
		DBName:     getenv("TEST_DB_NAME", "kassa_db_test"),
		DBSSLMode:  "disable",
	}
}

// Два независимых пула имитируют два процесса (webhook-server и CLI loader).
func TestPgFolderLocker_AcrossProcesses(t *testing.T) {
	cfg := integrationDBConfig(t)
	ctx := context.Background()

	poolA, err := db.NewPool(cfg)
	if err != nil {
		t.Fatalf("pool A: %v", err)
	}
	defer poolA.Close()
	poolB, err := db.NewPool(cfg)
	if err != nil {
		t.Fatalf("pool B: %v", err)
	}
	defer poolB.Close()

	processA := newPgFolderLocker(newFolderLockManager(), poolA.ConnectDedicated)
	processB := newPgFolderLocker(newFolderLockManager(), poolB.ConnectDedicated)
	key := "it/" + strconv.FormatInt(time.Now().UnixNano(), 10)

	release, _, err := processA.acquire(ctx, key, 10*time.Millisecond, time.Second)
	if err != nil {
		t.Fatalf("process A acquire: %v", err)
	}
	if _, _, err := processB.acquire(ctx, key, 10*time.Millisecond, 100*time.Millisecond); !errors.Is(err, errFolderLockTimeout) {
		t.Fatalf("process B acquire err = %v, want errFolderLockTimeout", err)
	}

	release()

	releaseB, _, err := processB.acquire(ctx, key, 10*time.Millisecond, time.Second)
	if err != nil {
		t.Fatalf("process B acquire after release: %v", err)
	}
	releaseB()
}
