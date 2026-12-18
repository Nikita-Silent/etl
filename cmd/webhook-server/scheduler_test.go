package main

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/user/go-frontol-loader/pkg/operations"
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

func TestSweepDates(t *testing.T) {
	loc := time.FixedZone("MSK", 3*60*60)
	before := sweepDates(time.Date(2026, 10, 7, 5, 0, 0, 0, loc), 6, 30)
	if want := []string{"2026-10-05", "2026-10-04", "2026-10-03", "2026-10-02", "2026-10-01", "2026-09-30"}; !slices.Equal(before, want) {
		t.Fatalf("before SCHEDULE_TIME = %v, want %v (no yesterday)", before, want)
	}
	after := sweepDates(time.Date(2026, 10, 7, 6, 30, 0, 0, loc), 6, 30)
	if len(after) != sweepWindowDays || after[0] != "2026-10-06" || after[6] != "2026-09-30" {
		t.Fatalf("after SCHEDULE_TIME = %v, want yesterday first, 7 dates", after)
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

func TestSweepEnqueuesReturnedDates(t *testing.T) {
	loc := time.FixedZone("MSK", 3*60*60)
	for _, tt := range []struct {
		name      string
		due       []string
		checkErr  error
		wantDates []string
	}{
		{name: "due dates in order", due: []string{"2026-10-06", "2026-10-03"}, wantDates: []string{"2026-10-06", "2026-10-03"}},
		{name: "nothing due", due: nil},
		{name: "registry unavailable", checkErr: errors.New("db down")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t, "")
			s.opStore = nil
			var asked []string
			orig := datesNeedingLoadFunc
			datesNeedingLoadFunc = func(ctx context.Context, s *Server, dates []string) ([]string, error) {
				asked = dates
				return tt.due, tt.checkErr
			}
			t.Cleanup(func() { datesNeedingLoadFunc = orig })

			s.sweep(context.Background(), time.Date(2026, 10, 7, 9, 0, 0, 0, loc), 6, 30)

			if len(asked) != sweepWindowDays || asked[0] != "2026-10-06" {
				t.Fatalf("asked dates = %v, want window from yesterday", asked)
			}
			queue := s.queueManager.GetOrCreateQueue(OperationTypeLoad)
			var got []string
			for queue.Size() > 0 {
				got = append(got, (<-queue.queue).Date)
			}
			if !slices.Equal(got, tt.wantDates) {
				t.Fatalf("queued = %v, want %v", got, tt.wantDates)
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

	// Реестр считает незагруженным только «вчера», и только после SCHEDULE_TIME.
	orig := datesNeedingLoadFunc
	datesNeedingLoadFunc = func(ctx context.Context, s *Server, dates []string) ([]string, error) {
		if dates[0] == "2026-10-06" {
			return dates[:1], nil
		}
		return nil, nil
	}
	t.Cleanup(func() { datesNeedingLoadFunc = orig })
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

	// Следующий таймер взводится после постановки задания в очередь: до
	// следующего SCHEDULE_TIME 24 ч, но sweep повторяется раз в 3 ч.
	second := clock.nextTimer(t)
	if second.delay != operations.RetryInterval {
		t.Fatalf("second timer delay = %v, want %v", second.delay, operations.RetryInterval)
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

// Плановая задача, дату которой уже закрыл другой запуск, не перезапрашивает кассы.
func TestSkipLoadedScheduledDate(t *testing.T) {
	for _, tt := range []struct {
		name     string
		done     bool
		checkErr error
		want     bool
	}{
		{name: "already completed", done: true, want: true},
		{name: "not loaded", done: false, want: false},
		{name: "registry error runs anyway", checkErr: errors.New("db down"), want: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t, "")
			s.opStore = nil
			orig := loadCompletedFunc
			loadCompletedFunc = func(ctx context.Context, s *Server, date string) (bool, error) {
				if date != "2026-10-06" {
					t.Errorf("checked %s, want 2026-10-06", date)
				}
				return tt.done, tt.checkErr
			}
			t.Cleanup(func() { loadCompletedFunc = orig })

			item := &QueueItem{OperationID: "op", Date: "2026-10-06", OperationType: OperationTypeLoad, Trigger: TriggerSchedule, Logger: s.logger}
			if got := s.skipLoadedScheduledDate(context.Background(), item); got != tt.want {
				t.Fatalf("skipLoadedScheduledDate() = %v, want %v", got, tt.want)
			}
		})
	}
}

// Переход на летнее и зимнее время: в день перехода запуск срабатывает ровно один
// раз (несуществующий час Go сдвигает на час), следующий — на следующий день.
func TestNextScheduledRunAcrossDST(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// 2026-03-08: 02:00 → 03:00, часа 02:30 нет; Go нормализует его в 01:30 EST.
	now := time.Date(2026, 3, 8, 1, 0, 0, 0, loc)
	spring := nextScheduledRun(now, 2, 30)
	if spring.Day() != 8 || !spring.After(now) {
		t.Fatalf("spring-forward run = %v, want once on Mar 8 after %v", spring, now)
	}
	if next := nextScheduledRun(spring, 2, 30); !next.Equal(time.Date(2026, 3, 9, 2, 30, 0, 0, loc)) {
		t.Fatalf("run after spring-forward = %v, want next day 02:30", next)
	}
	// 2026-11-01: 02:00 → 01:00, час 01:30 повторяется.
	fall := nextScheduledRun(time.Date(2026, 11, 1, 0, 0, 0, 0, loc), 1, 30)
	if fall.Day() != 1 || fall.Hour() != 1 || fall.Minute() != 30 {
		t.Fatalf("fall-back run = %v, want Nov 1 01:30", fall)
	}
	if next := nextScheduledRun(fall.Add(30*time.Minute), 1, 30); next.Day() != 2 {
		t.Fatalf("run after repeated hour = %v, want next day (fires once)", next)
	}
	if sweepDates(fall, 1, 30)[0] != "2026-10-31" {
		t.Fatalf("yesterday on fall-back day = %v", sweepDates(fall, 1, 30)[0])
	}
}
