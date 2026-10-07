package pipeline

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// fakeAdvisoryServer имитирует advisory-блокировки PostgreSQL, общие для всех процессов.
type fakeAdvisoryServer struct {
	mu     sync.Mutex
	owners map[string]*fakeAdvisoryConn
}

func newFakeAdvisoryServer() *fakeAdvisoryServer {
	return &fakeAdvisoryServer{owners: make(map[string]*fakeAdvisoryConn)}
}

type fakeAdvisoryConn struct {
	server *fakeAdvisoryServer
	closed bool
}

func (c *fakeAdvisoryConn) tryLock(_ context.Context, key string) (bool, error) {
	c.server.mu.Lock()
	defer c.server.mu.Unlock()
	if owner, ok := c.server.owners[key]; ok && owner != c {
		return false, nil
	}
	c.server.owners[key] = c
	return true, nil
}

func (c *fakeAdvisoryConn) unlock(_ context.Context, key string) error {
	c.server.mu.Lock()
	defer c.server.mu.Unlock()
	if c.server.owners[key] == c {
		delete(c.server.owners, key)
	}
	return nil
}

// close, как и в PostgreSQL, снимает все блокировки сессии.
func (c *fakeAdvisoryConn) close(_ context.Context) error {
	c.server.mu.Lock()
	defer c.server.mu.Unlock()
	c.closed = true
	for key, owner := range c.server.owners {
		if owner == c {
			delete(c.server.owners, key)
		}
	}
	return nil
}

// newFakeProcessLocker создает блокировщик отдельного «процесса»: свой локальный
// менеджер и общая фейковая БД.
func newFakeProcessLocker(server *fakeAdvisoryServer, conns *[]*fakeAdvisoryConn) *pgFolderLocker {
	return &pgFolderLocker{
		local: newFolderLockManager(),
		connect: func(context.Context) (advisoryConn, error) {
			conn := &fakeAdvisoryConn{server: server}
			if conns != nil {
				*conns = append(*conns, conn)
			}
			return conn, nil
		},
	}
}

func TestPgFolderLocker_BlocksOtherProcess(t *testing.T) {
	server := newFakeAdvisoryServer()
	webhook := newFakeProcessLocker(server, nil)
	cli := newFakeProcessLocker(server, nil)
	ctx := context.Background()

	release, _, err := webhook.acquire(ctx, "P13/P13", time.Millisecond, time.Second)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}

	if _, _, err := cli.acquire(ctx, "P13/P13", time.Millisecond, 20*time.Millisecond); !errors.Is(err, errFolderLockTimeout) {
		t.Fatalf("second process acquire err = %v, want errFolderLockTimeout", err)
	}

	// Другая папка не блокируется.
	releaseOther, _, err := cli.acquire(ctx, "N22/N22_Inter", time.Millisecond, 20*time.Millisecond)
	if err != nil {
		t.Fatalf("acquire other folder: %v", err)
	}
	releaseOther()

	release()
	release() // повторный вызов безопасен

	releaseCLI, _, err := cli.acquire(ctx, "P13/P13", time.Millisecond, time.Second)
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	releaseCLI()
}

func TestPgFolderLocker_WaitsUntilReleased(t *testing.T) {
	server := newFakeAdvisoryServer()
	first := newFakeProcessLocker(server, nil)
	second := newFakeProcessLocker(server, nil)
	ctx := context.Background()

	release, _, err := first.acquire(ctx, "P13/P13", time.Millisecond, time.Second)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	time.AfterFunc(20*time.Millisecond, release)

	releaseSecond, wait, err := second.acquire(ctx, "P13/P13", time.Millisecond, time.Second)
	if err != nil {
		t.Fatalf("second acquire: %v", err)
	}
	defer releaseSecond()
	if wait < 10*time.Millisecond {
		t.Fatalf("lock wait = %v, expected to wait for release", wait)
	}
}

func TestPgFolderLocker_ReleaseClosesConnection(t *testing.T) {
	server := newFakeAdvisoryServer()
	var conns []*fakeAdvisoryConn
	locker := newFakeProcessLocker(server, &conns)

	release, _, err := locker.acquire(context.Background(), "P13/P13", time.Millisecond, time.Second)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	release()

	if len(conns) != 1 || !conns[0].closed {
		t.Fatalf("expected dedicated connection to be closed after release, conns=%+v", conns)
	}
	if len(server.owners) != 0 {
		t.Fatalf("advisory locks still held: %+v", server.owners)
	}
}

func TestPgFolderLocker_TimeoutClosesConnectionAndReleasesLocal(t *testing.T) {
	server := newFakeAdvisoryServer()
	holder := newFakeProcessLocker(server, nil)
	var conns []*fakeAdvisoryConn
	waiter := newFakeProcessLocker(server, &conns)
	ctx := context.Background()

	release, _, err := holder.acquire(ctx, "P13/P13", time.Millisecond, time.Second)
	if err != nil {
		t.Fatalf("holder acquire: %v", err)
	}
	defer release()

	if _, _, err := waiter.acquire(ctx, "P13/P13", time.Millisecond, 10*time.Millisecond); !errors.Is(err, errFolderLockTimeout) {
		t.Fatalf("waiter err = %v, want timeout", err)
	}
	if len(conns) != 1 || !conns[0].closed {
		t.Fatal("connection must be closed after failed acquire")
	}
	// Локальная блокировка процесса-ожидающего не должна остаться захваченной.
	releaseLocal, _, err := waiter.local.acquire(ctx, "P13/P13", time.Millisecond, 0)
	if err != nil {
		t.Fatalf("local lock leaked after timeout: %v", err)
	}
	releaseLocal()
}

func TestPgFolderLocker_ConnectErrorReleasesLocal(t *testing.T) {
	locker := &pgFolderLocker{
		local: newFolderLockManager(),
		connect: func(context.Context) (advisoryConn, error) {
			return nil, errors.New("db down")
		},
	}
	if _, _, err := locker.acquire(context.Background(), "P13/P13", time.Millisecond, time.Second); err == nil {
		t.Fatal("expected connect error")
	}
	releaseLocal, _, err := locker.local.acquire(context.Background(), "P13/P13", time.Millisecond, 0)
	if err != nil {
		t.Fatalf("local lock leaked after connect error: %v", err)
	}
	releaseLocal()
}

func TestPgFolderLocker_ContextCanceledWhileWaiting(t *testing.T) {
	server := newFakeAdvisoryServer()
	holder := newFakeProcessLocker(server, nil)
	waiter := newFakeProcessLocker(server, nil)

	release, _, err := holder.acquire(context.Background(), "P13/P13", time.Millisecond, time.Second)
	if err != nil {
		t.Fatalf("holder acquire: %v", err)
	}
	defer release()

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(10*time.Millisecond, cancel)
	if _, _, err := waiter.acquire(ctx, "P13/P13", time.Millisecond, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiter err = %v, want context.Canceled", err)
	}
}
