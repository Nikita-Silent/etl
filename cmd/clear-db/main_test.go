package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/user/go-frontol-loader/pkg/models"
)

// scripts/clear-database.sql должен очищать те же таблицы, что и clear-db.
func TestClearDatabaseSQLMatchesClearableTables(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "scripts", "clear-database.sql"))
	if err != nil {
		t.Fatalf("read clear-database.sql: %v", err)
	}
	block := regexp.MustCompile(`(?s)TRUNCATE TABLE(.*?)CASCADE;`).FindSubmatch(data)
	if block == nil {
		t.Fatal("TRUNCATE statement not found in clear-database.sql")
	}
	got := regexp.MustCompile(`[a-z0-9_]+`).FindAllString(string(block[1]), -1)
	slices.Sort(got)

	want := models.ClearableTables()
	if !slices.Equal(got, want) {
		t.Fatalf("clear-database.sql tables differ from models.ClearableTables()\ngot:  %v\nwant: %v", got, want)
	}
}

func TestClearableTablesIncludeETLState(t *testing.T) {
	tables := models.ClearableTables()
	for _, table := range []string{"etl_file_load_state", "etl_file_parse_failures"} {
		if !slices.Contains(tables, table) {
			t.Fatalf("ClearableTables() missing %s", table)
		}
	}
	if slices.Contains(tables, "etl_operation_runs") {
		t.Fatal("ClearableTables() must keep etl_operation_runs history")
	}
}
