//go:build integration

package integration

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/user/go-frontol-loader/pkg/migrate"
)

// A missing DB_NAME is created via "postgres"; concurrent starters must not fail on the race.
func TestMigratorCreatesMissingDatabaseConcurrently(t *testing.T) {
	cfg := getTestDBConfig()
	name := fmt.Sprintf("etl-create test_%d", time.Now().UnixNano())
	adminCfg := *cfg
	adminCfg.DBName = "postgres"

	target := *cfg
	target.DBName = name
	t.Cleanup(func() {
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, fmt.Sprintf("host=%s port=%d user=%s password=%s dbname=postgres sslmode=disable",
			adminCfg.DBHost, adminCfg.DBPort, adminCfg.DBUser, adminCfg.DBPassword))
		if err != nil {
			t.Logf("cleanup connect: %v", err)
			return
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Logf("cleanup drop: %v", err)
		}
	})

	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Go(func() {
			m, err := migrate.NewMigrator(&target)
			if err == nil {
				err = m.Close()
			}
			errs[i] = err
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("starter %d: %v", i, err)
		}
	}

	m, err := migrate.NewMigrator(&target)
	if err != nil {
		t.Fatalf("NewMigrator on existing db: %v", err)
	}
	defer m.Close()
	if err := m.Up(); err != nil {
		t.Fatalf("Up: %v", err)
	}
	if st := m.GetStatus(); st.Error != nil || st.Dirty || st.Version == 0 {
		t.Fatalf("status = %+v", st)
	}
}

// Without CREATEDB the error must name the fix, not a bare SQLSTATE.
func TestMigratorMissingDatabaseWithoutCreatedbExplains(t *testing.T) {
	cfg := getTestDBConfig()
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, fmt.Sprintf("host=%s port=%d user=%s password=%s dbname=postgres sslmode=disable",
		cfg.DBHost, cfg.DBPort, cfg.DBUser, cfg.DBPassword))
	if err != nil {
		t.Fatalf("admin connect: %v", err)
	}

	role := fmt.Sprintf("etl_nocreate_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE ROLE "+role+" LOGIN NOCREATEDB PASSWORD 'pw#1'"); err != nil {
		admin.Close(ctx)
		t.Fatalf("create role: %v", err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(ctx, "DROP ROLE IF EXISTS "+role); err != nil {
			t.Logf("cleanup role: %v", err)
		}
		admin.Close(ctx)
	})

	target := *cfg
	target.DBUser = role
	target.DBPassword = "pw#1"
	target.DBName = role + "_missing"
	_, err = migrate.NewMigrator(&target)
	if err == nil || !strings.Contains(err.Error(), "grant CREATEDB") {
		t.Fatalf("NewMigrator err = %v, want hint about CREATEDB", err)
	}
}
