package main

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNextScheduledRun(t *testing.T) {
	loc := time.FixedZone("MSK", 3*60*60)
	tests := []struct {
		name string
		now  time.Time
		want time.Time
	}{
		{
			name: "before time today",
			now:  time.Date(2026, 10, 7, 5, 0, 0, 0, loc),
			want: time.Date(2026, 10, 7, 6, 30, 0, 0, loc),
		},
		{
			name: "exactly at time moves to tomorrow",
			now:  time.Date(2026, 10, 7, 6, 30, 0, 0, loc),
			want: time.Date(2026, 10, 8, 6, 30, 0, 0, loc),
		},
		{
			name: "after time today, month boundary",
			now:  time.Date(2026, 10, 31, 23, 0, 0, 0, loc),
			want: time.Date(2026, 11, 1, 6, 30, 0, 0, loc),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := nextScheduledRun(tt.now, 6, 30); !got.Equal(tt.want) {
				t.Fatalf("nextScheduledRun() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestScheduledLoadDateIsYesterday(t *testing.T) {
	runAt := time.Date(2026, 1, 1, 6, 30, 0, 0, time.UTC)
	if got := scheduledLoadDate(runAt); got != "2025-12-31" {
		t.Fatalf("scheduledLoadDate() = %q, want 2025-12-31", got)
	}
}

func TestEnqueueScheduledLoad(t *testing.T) {
	s := newTestServer(t, "")
	s.opStore = nil

	s.enqueueScheduledLoad(context.Background(), "2026-10-06")

	queue := s.queueManager.GetOrCreateQueue(OperationTypeLoad)
	if queue.Size() != 1 {
		t.Fatalf("load queue size = %d, want 1", queue.Size())
	}
	item := <-queue.queue
	if item.Date != "2026-10-06" || item.Trigger != TriggerSchedule || item.OperationType != OperationTypeLoad {
		t.Fatalf("unexpected queue item: date=%s trigger=%s type=%s", item.Date, item.Trigger, item.OperationType)
	}
}

func TestCatchUpScheduledLoad(t *testing.T) {
	loc := time.FixedZone("MSK", 3*60*60)
	tests := []struct {
		name        string
		now         time.Time
		completed   bool
		checkErr    error
		wantQueued  int
		wantChecked bool
	}{
		{name: "before schedule time", now: time.Date(2026, 10, 7, 5, 0, 0, 0, loc), wantQueued: 0},
		{name: "missed and not loaded", now: time.Date(2026, 10, 7, 9, 0, 0, 0, loc), wantQueued: 1, wantChecked: true},
		{name: "missed but already loaded", now: time.Date(2026, 10, 7, 9, 0, 0, 0, loc), completed: true, wantQueued: 0, wantChecked: true},
		{name: "registry unavailable", now: time.Date(2026, 10, 7, 9, 0, 0, 0, loc), checkErr: errors.New("db down"), wantQueued: 1, wantChecked: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t, "")
			s.opStore = nil

			var checkedDate string
			orig := hasCompletedLoadFunc
			hasCompletedLoadFunc = func(ctx context.Context, s *Server, date string) (bool, error) {
				checkedDate = date
				return tt.completed, tt.checkErr
			}
			t.Cleanup(func() { hasCompletedLoadFunc = orig })

			s.catchUpScheduledLoad(context.Background(), tt.now, 6, 30)

			if got := s.queueManager.GetQueueSize(OperationTypeLoad); got != tt.wantQueued {
				t.Fatalf("load queue size = %d, want %d", got, tt.wantQueued)
			}
			if tt.wantChecked && checkedDate != "2026-10-06" {
				t.Fatalf("checked date = %q, want 2026-10-06", checkedDate)
			}
			if !tt.wantChecked && checkedDate != "" {
				t.Fatalf("registry checked unexpectedly for %q", checkedDate)
			}
		})
	}
}

func TestStartSchedulerDisabled(t *testing.T) {
	s := newTestServer(t, "")
	if err := s.startScheduler(); err != nil {
		t.Fatalf("startScheduler() error = %v", err)
	}
	if s.stopScheduler != nil {
		t.Fatal("scheduler started with empty SCHEDULE_TIME")
	}
}

// fakeSchedulerClock подменяет часы и таймер планировщика: тест сам решает,
// когда «наступает» время запуска.
type fakeSchedulerClock struct {
	mu     sync.Mutex
	now    time.Time
	timers chan *fakeSchedulerTimer
}

type fakeSchedulerTimer struct {
	delay   time.Duration
	fire    chan time.Time
	stopped atomic.Bool
}

func installFakeSchedulerClock(t *testing.T, now time.Time) *fakeSchedulerClock {
	t.Helper()
	clock := &fakeSchedulerClock{now: now, timers: make(chan *fakeSchedulerTimer, 10)}

	origNow, origTimer := schedulerNow, schedulerTimer
	schedulerNow = func() time.Time {
		clock.mu.Lock()
		defer clock.mu.Unlock()
		return clock.now
	}
	schedulerTimer = func(d time.Duration) (<-chan time.Time, func() bool) {
		timer := &fakeSchedulerTimer{delay: d, fire: make(chan time.Time, 1)}
		clock.timers <- timer
		return timer.fire, func() bool { return !timer.stopped.Swap(true) }
	}
	t.Cleanup(func() { schedulerNow, schedulerTimer = origNow, origTimer })
	return clock
}

func (c *fakeSchedulerClock) set(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

func (c *fakeSchedulerClock) nextTimer(t *testing.T) *fakeSchedulerTimer {
	t.Helper()
	select {
	case timer := <-c.timers:
		return timer
	case <-time.After(2 * time.Second):
		t.Fatal("scheduler did not arm a timer")
		return nil
	}
}

func newSchedulerTestServer(t *testing.T) *Server {
	t.Helper()
	s := newTestServer(t, "")
	s.opStore = nil
	s.config.ScheduleTime = "06:30"
	s.config.ShutdownTimeout = 2 * time.Second

	orig := hasCompletedLoadFunc
	hasCompletedLoadFunc = func(ctx context.Context, s *Server, date string) (bool, error) {
		t.Errorf("unexpected catch-up check for %s", date)
		return true, nil
	}
	t.Cleanup(func() { hasCompletedLoadFunc = orig })
	return s
}

func stopWithin(t *testing.T, s *Server, timeout time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		s.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		t.Fatal("Stop() did not return: scheduler goroutine is still running")
	}
}

func TestSchedulerFiresDailyLoadForYesterday(t *testing.T) {
	loc := time.FixedZone("MSK", 3*60*60)
	clock := installFakeSchedulerClock(t, time.Date(2026, 10, 7, 5, 0, 0, 0, loc))
	s := newSchedulerTestServer(t)

	if err := s.startScheduler(); err != nil {
		t.Fatalf("startScheduler() error = %v", err)
	}
	t.Cleanup(func() { stopWithin(t, s, 3*time.Second) })

	first := clock.nextTimer(t)
	if first.delay != 90*time.Minute {
		t.Fatalf("first timer delay = %v, want 1h30m", first.delay)
	}
	if got := s.queueManager.GetQueueSize(OperationTypeLoad); got != 0 {
		t.Fatalf("load enqueued before schedule time: queue size %d", got)
	}

	clock.set(time.Date(2026, 10, 7, 6, 30, 0, 0, loc))
	first.fire <- time.Now()

	// Следующий таймер взводится после постановки задания в очередь.
	second := clock.nextTimer(t)
	if second.delay != 24*time.Hour {
		t.Fatalf("second timer delay = %v, want 24h", second.delay)
	}

	queue := s.queueManager.GetOrCreateQueue(OperationTypeLoad)
	if queue.Size() != 1 {
		t.Fatalf("load queue size = %d, want 1", queue.Size())
	}
	item := <-queue.queue
	if item.Date != "2026-10-06" || item.Trigger != TriggerSchedule {
		t.Fatalf("unexpected queue item: date=%s trigger=%s", item.Date, item.Trigger)
	}
}

func TestStopShutsDownScheduler(t *testing.T) {
	loc := time.FixedZone("MSK", 3*60*60)
	clock := installFakeSchedulerClock(t, time.Date(2026, 10, 7, 5, 0, 0, 0, loc))
	s := newSchedulerTestServer(t)

	if err := s.startScheduler(); err != nil {
		t.Fatalf("startScheduler() error = %v", err)
	}
	timer := clock.nextTimer(t)

	stopWithin(t, s, 3*time.Second)

	if !timer.stopped.Load() {
		t.Fatal("pending scheduler timer was not stopped")
	}
	// Срабатывание после остановки уже никто не читает: задание не появится.
	timer.fire <- time.Now()
	select {
	case extra := <-clock.timers:
		t.Fatalf("scheduler armed a new timer after Stop (delay %v)", extra.delay)
	case <-time.After(100 * time.Millisecond):
	}
	if got := s.queueManager.GetQueueSize(OperationTypeLoad); got != 0 {
		t.Fatalf("load queue size after Stop = %d, want 0", got)
	}
}
