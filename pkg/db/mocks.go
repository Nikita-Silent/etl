package db

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/user/go-frontol-loader/pkg/models"
)

// MockPool is a mock implementation of DatabasePool for testing
type MockPool struct {
	BeginTxFunc     func(ctx context.Context) (pgx.Tx, error)
	LoadDataFunc    func(ctx context.Context, tx pgx.Tx, tableName string, columns []string, rows [][]any) error
	LoadTxTableFunc func(ctx context.Context, tx pgx.Tx, tableName string, rows []models.TxRow) error
}

func (m *MockPool) Close() {}

func (m *MockPool) BeginTx(ctx context.Context) (pgx.Tx, error) {
	if m.BeginTxFunc != nil {
		return m.BeginTxFunc(ctx)
	}
	return nil, nil
}

func (m *MockPool) LoadData(ctx context.Context, tx pgx.Tx, tableName string, columns []string, rows [][]any) error {
	if m.LoadDataFunc != nil {
		return m.LoadDataFunc(ctx, tx, tableName, columns, rows)
	}
	return nil
}

func (m *MockPool) LoadTxTable(ctx context.Context, tx pgx.Tx, tableName string, rows []models.TxRow) error {
	if m.LoadTxTableFunc != nil {
		return m.LoadTxTableFunc(ctx, tx, tableName, rows)
	}
	return nil
}
