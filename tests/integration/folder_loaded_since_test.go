//go:build integration

package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/user/go-frontol-loader/pkg/db"
	"github.com/user/go-frontol-loader/pkg/migrate"
	"github.com/user/go-frontol-loader/pkg/models"
	"github.com/user/go-frontol-loader/pkg/repository"
)

func TestFolderLoadedSince(t *testing.T) {
	cfg := getTestDBConfig()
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

	folder := fmt.Sprintf("IT/since_%d", time.Now().UnixNano())
	const date = "2024-12-18"
	before := time.Now().Add(-time.Minute)

	if loaded, err := loader.FolderLoadedSince(ctx, folder, date, before); err != nil || loaded {
		t.Fatalf("empty registry: loaded=%v err=%v", loaded, err)
	}

	remote := "/response/" + folder + "/response.txt"
	state := &models.FileLoadState{
		LogicalKey: remote + "|" + date, RemotePath: remote, RequestedDate: date,
		SourceFolder: folder, ContentHash: "h",
	}
	if err := loader.LoadFileDataWithState(ctx, state, models.ParsedTransactions{}); err != nil {
		t.Fatalf("LoadFileDataWithState: %v", err)
	}

	cases := []struct {
		name   string
		folder string
		date   string
		since  time.Time
		want   bool
	}{
		{"loaded after since", folder, date, before, true},
		{"loaded before since", folder, date, time.Now().Add(time.Minute), false},
		{"other date", folder, "2024-12-19", before, false},
		{"other folder", folder + "x", date, before, false},
	}
	for _, tc := range cases {
		loaded, err := loader.FolderLoadedSince(ctx, tc.folder, tc.date, tc.since)
		if err != nil || loaded != tc.want {
			t.Errorf("%s: loaded=%v err=%v, want %v", tc.name, loaded, err, tc.want)
		}
	}
}

// Повторная выгрузка того же содержимого (быстрый путь по хешу) тоже видна FolderLoadedSince.
func TestTouchFileLoadStateMakesFolderLoadedSince(t *testing.T) {
	cfg := getTestDBConfig()
	pool, err := db.NewPool(cfg)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer pool.Close()
	loader := repository.NewLoader(pool)
	ctx := context.Background()

	folder := fmt.Sprintf("IT/touch_%d", time.Now().UnixNano())
	const date = "2024-12-18"
	remote := "/response/" + folder + "/response.txt"
	state := &models.FileLoadState{LogicalKey: remote + "|" + date, RemotePath: remote, RequestedDate: date, SourceFolder: folder, ContentHash: "h"}
	if err := loader.LoadFileDataWithState(ctx, state, models.ParsedTransactions{}); err != nil {
		t.Fatalf("LoadFileDataWithState: %v", err)
	}
	since := time.Now().Add(time.Minute) // «после загрузки» с запасом на расхождение часов
	if loaded, _ := loader.FolderLoadedSince(ctx, folder, date, since); loaded {
		t.Fatal("loaded before touch")
	}
	if _, err := pool.Exec(ctx, `UPDATE etl_file_load_state SET updated_at = updated_at - interval '1 hour' WHERE logical_key = $1`, state.LogicalKey); err != nil {
		t.Fatal(err)
	}
	since = time.Now().Add(-time.Minute)
	if loaded, _ := loader.FolderLoadedSince(ctx, folder, date, since); loaded {
		t.Fatal("loaded before touch (aged row)")
	}
	if err := loader.TouchFileLoadState(ctx, state.LogicalKey); err != nil {
		t.Fatalf("TouchFileLoadState: %v", err)
	}
	if loaded, err := loader.FolderLoadedSince(ctx, folder, date, since); err != nil || !loaded {
		t.Fatalf("after touch: loaded=%v err=%v", loaded, err)
	}
}
