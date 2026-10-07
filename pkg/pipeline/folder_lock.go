package pipeline

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

var errFolderLockTimeout = errors.New("folder lock timeout")

// folderLocker сериализует обработку одной папки кассы.
// acquire возвращает функцию освобождения и время ожидания блокировки.
type folderLocker interface {
	acquire(ctx context.Context, key string, retryDelay, timeout time.Duration) (func(), time.Duration, error)
}

// folderLockManager — блокировка внутри одного процесса.
type folderLockManager struct {
	mu    sync.Mutex
	locks map[string]struct{}
}

func newFolderLockManager() *folderLockManager {
	return &folderLockManager{locks: make(map[string]struct{})}
}

var defaultFolderLocks = newFolderLockManager()

func (m *folderLockManager) acquire(ctx context.Context, key string, retryDelay, timeout time.Duration) (func(), time.Duration, error) {
	startedAt := time.Now()
	err := retryUntil(ctx, startedAt.Add(timeout), retryDelay, func() (bool, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if _, exists := m.locks[key]; exists {
			return false, nil
		}
		m.locks[key] = struct{}{}
		return true, nil
	})
	if err != nil {
		return nil, time.Since(startedAt), err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			m.mu.Lock()
			delete(m.locks, key)
			m.mu.Unlock()
		})
	}, time.Since(startedAt), nil
}

// advisoryConn — соединение, на котором держится сессионная advisory-блокировка.
type advisoryConn interface {
	tryLock(ctx context.Context, key string) (bool, error)
	unlock(ctx context.Context, key string) error
	close(ctx context.Context) error
}

// advisoryLockSQLKey задает пространство имен ключей, чтобы не пересекаться
// с другими пользователями advisory-блокировок в той же БД.
func advisoryLockSQLKey(key string) string {
	return "frontol-etl:folder:" + key
}

type pgAdvisoryConn struct {
	conn *pgx.Conn
}

func (c *pgAdvisoryConn) tryLock(ctx context.Context, key string) (bool, error) {
	var locked bool
	err := c.conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, advisoryLockSQLKey(key)).Scan(&locked)
	return locked, err
}

func (c *pgAdvisoryConn) unlock(ctx context.Context, key string) error {
	_, err := c.conn.Exec(ctx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, advisoryLockSQLKey(key))
	return err
}

func (c *pgAdvisoryConn) close(ctx context.Context) error {
	return c.conn.Close(ctx)
}

// pgFolderLocker блокирует папку и внутри процесса, и между процессами
// (webhook-server, CLI loader, несколько реплик) через pg_try_advisory_lock.
// Блокировка сессионная: если процесс упадет, PostgreSQL снимет ее вместе с соединением.
type pgFolderLocker struct {
	local   folderLocker
	connect func(ctx context.Context) (advisoryConn, error)
}

func newPgFolderLocker(local folderLocker, connect func(ctx context.Context) (*pgx.Conn, error)) *pgFolderLocker {
	return &pgFolderLocker{
		local: local,
		connect: func(ctx context.Context) (advisoryConn, error) {
			conn, err := connect(ctx)
			if err != nil {
				return nil, err
			}
			return &pgAdvisoryConn{conn: conn}, nil
		},
	}
}

func (l *pgFolderLocker) acquire(ctx context.Context, key string, retryDelay, timeout time.Duration) (func(), time.Duration, error) {
	startedAt := time.Now()
	deadline := startedAt.Add(timeout)

	// Сначала локальная блокировка: горутины одного процесса ждут без
	// лишних соединений с БД.
	releaseLocal, _, err := l.local.acquire(ctx, key, retryDelay, timeout)
	if err != nil {
		return nil, time.Since(startedAt), err
	}

	conn, err := l.connect(ctx)
	if err != nil {
		releaseLocal()
		return nil, time.Since(startedAt), fmt.Errorf("open advisory lock connection: %w", err)
	}

	err = retryUntil(ctx, deadline, retryDelay, func() (bool, error) {
		return conn.tryLock(ctx, key)
	})
	if err != nil {
		_ = conn.close(context.Background())
		releaseLocal()
		return nil, time.Since(startedAt), err
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			// Контекст запуска может быть уже отменен, а блокировку снять нужно всегда.
			unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = conn.unlock(unlockCtx, key)
			// Закрытие соединения в любом случае снимает сессионную блокировку.
			_ = conn.close(unlockCtx)
			releaseLocal()
		})
	}, time.Since(startedAt), nil
}

// retryUntil вызывает try, пока он не вернет true, ошибку, не наступит deadline
// или не будет отменен ctx.
func retryUntil(ctx context.Context, deadline time.Time, retryDelay time.Duration, try func() (bool, error)) error {
	if retryDelay <= 0 {
		retryDelay = 100 * time.Millisecond
	}
	for {
		ok, err := try()
		if err != nil {
			return err
		}
		if ok {
			return nil
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			return errFolderLockTimeout
		}
		waitFor := min(retryDelay, remaining)

		timer := time.NewTimer(waitFor)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
