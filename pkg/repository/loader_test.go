package repository

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/user/go-frontol-loader/pkg/models"
)

type fakeTx struct {
	commitCalls   int
	rollbackCalls int
	execSQL       []string
	querySQL      []string
	collision     string // таблица, в которой проверка даты находит чужую строку
}

func (f *fakeTx) Begin(ctx context.Context) (pgx.Tx, error) { return f, nil }
func (f *fakeTx) Commit(ctx context.Context) error {
	f.commitCalls++
	return nil
}
func (f *fakeTx) Rollback(ctx context.Context) error {
	f.rollbackCalls++
	return nil
}
func (f *fakeTx) CopyFrom(ctx context.Context, tableName pgx.Identifier, columnNames []string, rowSrc pgx.CopyFromSource) (int64, error) {
	return 0, nil
}
func (f *fakeTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults { return nil }
func (f *fakeTx) LargeObjects() pgx.LargeObjects                               { return pgx.LargeObjects{} }
func (f *fakeTx) Prepare(ctx context.Context, name, sql string) (*pgconn.StatementDescription, error) {
	return nil, nil
}
func (f *fakeTx) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	f.execSQL = append(f.execSQL, sql)
	return pgconn.CommandTag{}, nil
}
func (f *fakeTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return nil, nil
}
func (f *fakeTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	f.querySQL = append(f.querySQL, sql)
	if f.collision != "" && strings.Contains(sql, f.collision) {
		return fakeRow{id: 2, date: "2024-11-30"}
	}
	return fakeRow{err: pgx.ErrNoRows}
}
func (f *fakeTx) Conn() *pgx.Conn { return nil }

type loaderDBMock struct {
	beginTxFunc     func(ctx context.Context) (pgx.Tx, error)
	loadTxTableFunc func(ctx context.Context, tx pgx.Tx, tableName string, rows []models.TxRow) error
}

func (m *loaderDBMock) BeginTx(ctx context.Context) (pgx.Tx, error) {
	if m.beginTxFunc != nil {
		return m.beginTxFunc(ctx)
	}
	return &fakeTx{}, nil
}
func (m *loaderDBMock) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return nil, nil
}
func (m *loaderDBMock) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return nil
}
func (m *loaderDBMock) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (m *loaderDBMock) LoadTxTable(ctx context.Context, tx pgx.Tx, tableName string, rows []models.TxRow) error {
	if m.loadTxTableFunc != nil {
		return m.loadTxTableFunc(ctx, tx, tableName, rows)
	}
	return nil
}

// TestIsRetryableError tests the retryable error detection.
func TestIsRetryableError(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		{
			name:     "nil error",
			err:      nil,
			expected: false,
		},
		{
			name: "serialization failure",
			err: &pgconn.PgError{
				Code: "40001",
			},
			expected: true,
		},
		{
			name: "deadlock detected",
			err: &pgconn.PgError{
				Code: "40P01",
			},
			expected: true,
		},
		{
			name: "other PostgreSQL error",
			err: &pgconn.PgError{
				Code: "23505",
			},
			expected: false,
		},
		{
			name:     "error with deadlock in message",
			err:      &testError{msg: "deadlock detected"},
			expected: true,
		},
		{
			name:     "error with serialization in message",
			err:      &testError{msg: "serialization failure occurred"},
			expected: true,
		},
		{
			name:     "regular error",
			err:      &testError{msg: "connection refused"},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isRetryableError(tt.err)
			if result != tt.expected {
				t.Errorf("isRetryableError() = %v, want %v", result, tt.expected)
			}
		})
	}
}

// testError is a simple error implementation for testing.
type testError struct {
	msg string
}

func (e *testError) Error() string {
	return e.msg
}

func TestToInt64(t *testing.T) {
	tests := []struct {
		name   string
		input  any
		want   int64
		wantOK bool
	}{
		{name: "int64", input: int64(10), want: 10, wantOK: true},
		{name: "int32", input: int32(5), want: 5, wantOK: true},
		{name: "int", input: int(7), want: 7, wantOK: true},
		{name: "float64", input: float64(3.9), want: 3, wantOK: true},
		{name: "float32", input: float32(2.1), want: 2, wantOK: true},
		{name: "string", input: "1", want: 0, wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := toInt64(tt.input)
			if ok != tt.wantOK {
				t.Fatalf("toInt64() ok = %v, want %v", ok, tt.wantOK)
			}
			if got != tt.want {
				t.Fatalf("toInt64() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestToFloat64(t *testing.T) {
	tests := []struct {
		name   string
		input  any
		want   float64
		wantOK bool
	}{
		{name: "float64", input: float64(1.5), want: 1.5, wantOK: true},
		{name: "float32", input: float32(2.25), want: 2.25, wantOK: true},
		{name: "int64", input: int64(9), want: 9, wantOK: true},
		{name: "int", input: int(3), want: 3, wantOK: true},
		{name: "string", input: "2", want: 0, wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := toFloat64(tt.input)
			if ok != tt.wantOK {
				t.Fatalf("toFloat64() ok = %v, want %v", ok, tt.wantOK)
			}
			if got != tt.want {
				t.Fatalf("toFloat64() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestToTime(t *testing.T) {
	now := time.Now()

	tests := []struct {
		name   string
		input  any
		want   time.Time
		wantOK bool
	}{
		{name: "time", input: now, want: now, wantOK: true},
		{name: "nil", input: nil, want: time.Time{}, wantOK: false},
		{name: "string", input: "2024-01-01", want: time.Time{}, wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := toTime(tt.input)
			if ok != tt.wantOK {
				t.Fatalf("toTime() ok = %v, want %v", ok, tt.wantOK)
			}
			if ok && !got.Equal(tt.want) {
				t.Fatalf("toTime() = %v, want %v", got, tt.want)
			}
			if !ok && !got.IsZero() {
				t.Fatalf("toTime() = %v, want zero time", got)
			}
		})
	}
}

func TestFormatTxValue(t *testing.T) {
	nonZeroDate := time.Date(2024, 3, 15, 0, 0, 0, 0, time.UTC)
	nonZeroTime := time.Date(2024, 3, 15, 12, 34, 56, 0, time.UTC)

	tests := []struct {
		name string
		kind models.TxColumnKind
		val  any
		want string
	}{
		{name: "nil_value", kind: models.TxColumnString, val: nil, want: ""},
		{name: "string_value", kind: models.TxColumnString, val: "hello", want: "hello"},
		{name: "byte_string", kind: models.TxColumnString, val: []byte("bytes"), want: "bytes"},
		{name: "int64_value", kind: models.TxColumnInt64, val: int64(5), want: "5"},
		{name: "int_value", kind: models.TxColumnInt64, val: int(7), want: "7"},
		{name: "float_value", kind: models.TxColumnFloat64, val: float64(1.5), want: "1.5"},
		{name: "float_from_int", kind: models.TxColumnFloat64, val: int(2), want: "2"},
		{name: "nan", kind: models.TxColumnFloat64, val: math.NaN(), want: "NaN"},
		{name: "pos_inf", kind: models.TxColumnFloat64, val: math.Inf(1), want: "+Inf"},
		{name: "neg_inf", kind: models.TxColumnFloat64, val: math.Inf(-1), want: "-Inf"},
		{name: "date_value", kind: models.TxColumnDate, val: nonZeroDate, want: "15.03.2024"},
		{name: "zero_date", kind: models.TxColumnDate, val: time.Time{}, want: ""},
		{name: "time_value", kind: models.TxColumnTime, val: nonZeroTime, want: "12:34:56"},
		{name: "zero_time", kind: models.TxColumnTime, val: time.Time{}, want: ""},
		{name: "wrong_type", kind: models.TxColumnTime, val: "12:00:00", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatTxValue(tt.kind, tt.val); got != tt.want {
				t.Fatalf("formatTxValue() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRetryPolicyBackoffCapsAtMax(t *testing.T) {
	policy := retryPolicy{initialBackoff: 100 * time.Millisecond, maxBackoff: 250 * time.Millisecond}
	if got := policy.retryBackoff(0); got != 100*time.Millisecond {
		t.Fatalf("retryBackoff(0) = %v, want %v", got, 100*time.Millisecond)
	}
	if got := policy.retryBackoff(1); got != 200*time.Millisecond {
		t.Fatalf("retryBackoff(1) = %v, want %v", got, 200*time.Millisecond)
	}
	if got := policy.retryBackoff(3); got != 250*time.Millisecond {
		t.Fatalf("retryBackoff(3) = %v, want %v", got, 250*time.Millisecond)
	}
}

func TestLoadFileDataLoadsTablesInDeterministicOrder(t *testing.T) {
	order := make([]string, 0, 3)
	tx := &fakeTx{}
	loader := newLoaderWithDB(&loaderDBMock{
		beginTxFunc: func(ctx context.Context) (pgx.Tx, error) {
			return tx, nil
		},
		loadTxTableFunc: func(ctx context.Context, tx pgx.Tx, tableName string, rows []models.TxRow) error {
			order = append(order, tableName)
			return nil
		},
	})
	loader.policy = retryPolicy{maxRetries: 1, initialBackoff: 0, maxBackoff: 0}

	transactions := models.ParsedTransactions{
		"tx_special_price_3":        {models.TxSpecialPrice3{TransactionIDUnique: 10}},
		"tx_bonus_accrual_9":        {models.TxBonusAccrual9{TransactionIDUnique: 20}},
		"tx_item_registration_1_11": {models.TxItemRegistration1_11{TransactionIDUnique: 1}},
	}

	if err := loader.LoadFileData(context.Background(), transactions); err != nil {
		t.Fatalf("LoadFileData() unexpected error: %v", err)
	}
	want := []string{"tx_bonus_accrual_9", "tx_item_registration_1_11", "tx_special_price_3"}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("LoadFileData() order = %v, want %v", order, want)
		}
	}
	if tx.commitCalls != 1 {
		t.Fatalf("Commit() calls = %d, want 1", tx.commitCalls)
	}
}

func TestLoadFileDataRetriesRetryableErrors(t *testing.T) {
	attempts := 0
	loader := newLoaderWithDB(&loaderDBMock{
		beginTxFunc: func(ctx context.Context) (pgx.Tx, error) {
			return &fakeTx{}, nil
		},
		loadTxTableFunc: func(ctx context.Context, tx pgx.Tx, tableName string, rows []models.TxRow) error {
			attempts++
			if attempts == 1 {
				return &pgconn.PgError{Code: "40001"}
			}
			return nil
		},
	})
	loader.policy = retryPolicy{maxRetries: 2, initialBackoff: 0, maxBackoff: 0}

	err := loader.LoadFileData(context.Background(), models.ParsedTransactions{
		"tx_item_registration_1_11": {models.TxItemRegistration1_11{TransactionIDUnique: 1}},
	})
	if err != nil {
		t.Fatalf("LoadFileData() unexpected error: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("LoadFileData() attempts = %d, want 2", attempts)
	}
}

func TestLoadFileDataStopsOnNonRetryableErrors(t *testing.T) {
	attempts := 0
	loader := newLoaderWithDB(&loaderDBMock{
		beginTxFunc: func(ctx context.Context) (pgx.Tx, error) {
			return &fakeTx{}, nil
		},
		loadTxTableFunc: func(ctx context.Context, tx pgx.Tx, tableName string, rows []models.TxRow) error {
			attempts++
			return errors.New("constraint violation")
		},
	})
	loader.policy = retryPolicy{maxRetries: 3, initialBackoff: 0, maxBackoff: 0}

	err := loader.LoadFileData(context.Background(), models.ParsedTransactions{
		"tx_item_registration_1_11": {models.TxItemRegistration1_11{TransactionIDUnique: 1}},
	})
	if err == nil {
		t.Fatal("LoadFileData() expected error, got nil")
	}
	if attempts != 1 {
		t.Fatalf("LoadFileData() attempts = %d, want 1", attempts)
	}
}

type fakeRow struct {
	id   int64
	date string
	err  error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*int64) = r.id
	*dest[1].(*string) = r.date
	return nil
}

func TestLoadFileDataWithStateNeverDeletes(t *testing.T) {
	tx := &fakeTx{}
	loader := newLoaderWithDB(&loaderDBMock{beginTxFunc: func(ctx context.Context) (pgx.Tx, error) { return tx, nil }})
	loader.policy = retryPolicy{maxRetries: 1}
	transactions := models.ParsedTransactions{
		"tx_special_price_3": {models.TxSpecialPrice3{TransactionIDUnique: 11}},
		"tx_bonus_accrual_9": {models.TxBonusAccrual9{TransactionIDUnique: 21}},
	}
	state := &models.FileLoadState{LogicalKey: "/response/P13/response.txt|2024-12-01", SourceFolder: "P13/P13", RequestedDate: "2024-12-01"}

	if err := loader.LoadFileDataWithState(context.Background(), state, transactions); err != nil {
		t.Fatalf("LoadFileDataWithState() unexpected error: %v", err)
	}
	if len(tx.querySQL) != 2 || !strings.Contains(tx.querySQL[0], "tx_bonus_accrual_9") || !strings.Contains(tx.querySQL[1], "tx_special_price_3") {
		t.Fatalf("collision checks = %v, want one per table in order", tx.querySQL)
	}
	if len(tx.execSQL) != 1 || !strings.Contains(tx.execSQL[0], "etl_file_load_state") {
		t.Fatalf("Exec() = %v, want only etl_file_load_state upsert", tx.execSQL)
	}
	if tx.commitCalls != 1 {
		t.Fatalf("commit calls = %d, want 1", tx.commitCalls)
	}
}

func TestLoadFileDataWithStateRejectsDateCollision(t *testing.T) {
	tx := &fakeTx{collision: "tx_special_price_3"}
	loads := 0
	loader := newLoaderWithDB(&loaderDBMock{
		beginTxFunc: func(ctx context.Context) (pgx.Tx, error) { return tx, nil },
		loadTxTableFunc: func(ctx context.Context, tx pgx.Tx, tableName string, rows []models.TxRow) error {
			loads++
			return nil
		},
	})
	loader.policy = retryPolicy{maxRetries: 3}
	transactions := models.ParsedTransactions{"tx_special_price_3": {models.TxSpecialPrice3{TransactionIDUnique: 2}}}
	state := &models.FileLoadState{SourceFolder: "P13/P13", RequestedDate: "2024-12-01"}

	err := loader.LoadFileDataWithState(context.Background(), state, transactions)
	if !errors.Is(err, ErrTxIDDateCollision) {
		t.Fatalf("LoadFileDataWithState() err = %v, want ErrTxIDDateCollision", err)
	}
	if loads != 0 || tx.commitCalls != 0 || len(tx.querySQL) != 1 {
		t.Fatalf("loads = %d, commits = %d, checks = %d; want no load, no commit, no retry", loads, tx.commitCalls, len(tx.querySQL))
	}
}

func newLoaderWithDB(database loaderDB) *Loader {
	return &Loader{
		db: database,
		policy: retryPolicy{
			maxRetries:     defaultMaxLoadRetries,
			initialBackoff: defaultInitialRetryBackoff,
			maxBackoff:     defaultMaxRetryBackoff,
		},
	}
}
