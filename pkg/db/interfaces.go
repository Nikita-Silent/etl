package db

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/user/go-frontol-loader/pkg/models"
)

// DatabasePool defines the interface for database operations
// This allows for easier testing with mocks
type DatabasePool interface {
	Close()
	BeginTx(ctx context.Context) (pgx.Tx, error)

	// Load methods used by the current schema-driven loader path.
	LoadData(ctx context.Context, tx pgx.Tx, tableName string, columns []string, rows [][]any) error
	LoadTxTable(ctx context.Context, tx pgx.Tx, tableName string, rows []models.TxRow) error
}

// Ensure Pool implements DatabasePool interface
var _ DatabasePool = (*Pool)(nil)
