//go:build integration

package integration

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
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

// TestDatesNeedingLoad проверяет SQL sweep планировщика на реальной БД (§6 спеки).
func TestDatesNeedingLoad(t *testing.T) {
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
	prefix := fmt.Sprintf("op_dates_needing_%d_", time.Now().UnixNano())
	// defer, не t.Cleanup: Cleanup выполнился бы после pool.Close, строки оставались бы
	// и ломали повторный прогон на той же БД (запрос считает попытки по дате).
	defer func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM etl_operation_runs WHERE operation_id LIKE $1`, prefix+"%")
	}()

	now := time.Now()
	seq := 0
	seed := func(opType string, status operations.Status, date string, age time.Duration) {
		t.Helper()
		seq++
		if err := store.Update(ctx, operations.Record{
			OperationID:   fmt.Sprintf("%s%d", prefix, seq),
			OperationType: opType,
			Status:        status,
			Date:          date,
			Component:     "integration-test",
			StartedAt:     now.Add(-age),
			UpdatedAt:     now.Add(-age),
		}); err != nil {
			t.Fatalf("seed %s %s: %v", opType, date, err)
		}
	}

	const (
		completed        = "2001-02-01" // failed, затем completed
		cliCompleted     = "2001-02-02" // completed только у cli_load
		completedPartial = "2001-02-03" // completed, затем partial: completed выигрывает
		queuedRecent     = "2001-02-04" // queued 2 ч назад: рано повторять
		queuedOld        = "2001-02-05" // queued 4 ч назад (рестарт после queued): пора
		manyRecent       = "2001-02-06" // 8 попыток, последняя 4 ч назад: ждём 24 ч
		manyOld          = "2001-02-07" // 8 попыток, последняя 25 ч назад: пора
		downloadOnly     = "2001-02-08" // download не считается загрузкой
		empty            = "2001-02-09" // операций нет
	)
	seed("load", operations.StatusFailed, completed, 5*time.Hour)
	seed("load", operations.StatusCompleted, completed, 4*time.Hour)
	seed("cli_load", operations.StatusCompleted, cliCompleted, 30*time.Hour)
	seed("load", operations.StatusCompleted, completedPartial, 6*time.Hour)
	seed("load", operations.StatusPartial, completedPartial, 5*time.Hour)
	seed("load", operations.StatusQueued, queuedRecent, 2*time.Hour)
	seed("load", operations.StatusQueued, queuedOld, 4*time.Hour)
	for i := range operations.SlowRetryAfter {
		seed("load", operations.StatusFailed, manyRecent, time.Duration(4+i)*time.Hour)
		seed("load", operations.StatusPartial, manyOld, time.Duration(25+i)*time.Hour)
	}
	seed("download", operations.StatusCompleted, downloadOnly, time.Hour)

	got, err := store.DatesNeedingLoad(ctx, []string{empty, downloadOnly, manyOld, manyRecent, queuedOld, queuedRecent, completedPartial, cliCompleted, completed})
	if err != nil {
		t.Fatalf("DatesNeedingLoad(): %v", err)
	}
	want := []string{empty, downloadOnly, manyOld, queuedOld}
	if !slices.Equal(got, want) {
		t.Fatalf("DatesNeedingLoad() = %v, want %v", got, want)
	}

	for date, wantDone := range map[string]bool{completed: true, cliCompleted: true, completedPartial: true, queuedOld: false, downloadOnly: false, empty: false} {
		done, err := store.LoadCompleted(ctx, date)
		if err != nil {
			t.Fatalf("LoadCompleted(%s): %v", date, err)
		}
		if done != wantDone {
			t.Errorf("LoadCompleted(%s) = %v, want %v", date, done, wantDone)
		}
	}
}
