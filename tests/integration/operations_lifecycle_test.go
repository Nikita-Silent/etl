//go:build integration

package integration

import (
	"context"
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"github.com/user/go-frontol-loader/pkg/db"
	"github.com/user/go-frontol-loader/pkg/logger"
	"github.com/user/go-frontol-loader/pkg/migrate"
	"github.com/user/go-frontol-loader/pkg/operations"
)

// TestOperationStatusTransitionsAreMonotonic воспроизводит гонку etl-bhv на реальной БД:
// воркер успевает записать processing/completed раньше, чем обработчик — queued.
// Опоздавшие записи не должны откатывать статус назад.
func TestOperationStatusTransitionsAreMonotonic(t *testing.T) {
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

	store := operations.NewStore(cfg, logger.New(logger.Config{Output: io.Discard, Format: "json"}))
	defer store.Close()

	ctx := context.Background()
	opID := fmt.Sprintf("op_lifecycle_%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM etl_operation_runs WHERE operation_id = $1`, opID)
	})

	write := func(status operations.Status) {
		t.Helper()
		if err := store.Update(ctx, operations.Record{
			OperationID:   opID,
			OperationType: "load",
			Status:        status,
			Component:     "integration-test",
		}); err != nil {
			t.Fatalf("Update(%s): %v", status, err)
		}
	}
	current := func() operations.Status {
		t.Helper()
		var status string
		if err := pool.QueryRow(ctx, `SELECT status FROM etl_operation_runs WHERE operation_id = $1`, opID).Scan(&status); err != nil {
			t.Fatalf("read status: %v", err)
		}
		return operations.Status(status)
	}

	steps := []struct {
		write operations.Status
		want  operations.Status
	}{
		{operations.StatusProcessing, operations.StatusProcessing},
		{operations.StatusQueued, operations.StatusProcessing}, // опоздавший queued
		{operations.StatusProcessing, operations.StatusProcessing},
		{operations.StatusCompleted, operations.StatusCompleted},
		{operations.StatusQueued, operations.StatusCompleted},
		{operations.StatusTimeoutReported, operations.StatusCompleted},
		{operations.StatusFailed, operations.StatusCompleted},
	}
	for i, step := range steps {
		write(step.write)
		if got := current(); got != step.want {
			t.Fatalf("step %d: after writing %s status = %s, want %s", i, step.write, got, step.want)
		}
	}
}

// TestHasCompletedLoad проверяет SQL догоняющего запуска планировщика на реальной БД:
// засчитывается только load со статусом completed за ту же дату.
func TestHasCompletedLoad(t *testing.T) {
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

	store := operations.NewStore(cfg, logger.New(logger.Config{Output: io.Discard, Format: "json"}))
	defer store.Close()

	ctx := context.Background()
	prefix := fmt.Sprintf("op_has_completed_%d_", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM etl_operation_runs WHERE operation_id LIKE $1`, prefix+"%")
	})

	const (
		completedDate = "2001-02-03"
		partialDate   = "2001-02-04"
		downloadDate  = "2001-02-05"
		emptyDate     = "2001-02-06"
	)
	seed := []struct {
		id      string
		opType  string
		status  operations.Status
		forDate string
	}{
		{"failed", "load", operations.StatusFailed, completedDate},
		{"completed", "load", operations.StatusCompleted, completedDate},
		{"partial", "load", operations.StatusPartial, partialDate},
		{"processing", "load", operations.StatusProcessing, partialDate},
		{"download", "download", operations.StatusCompleted, downloadDate},
	}
	for _, r := range seed {
		if err := store.Update(ctx, operations.Record{
			OperationID:   prefix + r.id,
			OperationType: r.opType,
			Status:        r.status,
			Date:          r.forDate,
			Component:     "integration-test",
		}); err != nil {
			t.Fatalf("seed %s: %v", r.id, err)
		}
	}

	for _, tc := range []struct {
		date string
		want bool
	}{
		{completedDate, true},
		{partialDate, false},
		{downloadDate, false},
		{emptyDate, false},
	} {
		got, err := store.HasCompletedLoad(ctx, tc.date)
		if err != nil {
			t.Fatalf("HasCompletedLoad(%s): %v", tc.date, err)
		}
		if got != tc.want {
			t.Errorf("HasCompletedLoad(%s) = %v, want %v", tc.date, got, tc.want)
		}
	}
}
