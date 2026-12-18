package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/user/go-frontol-loader/pkg/logger"
	"github.com/user/go-frontol-loader/pkg/operations"
)

var (
	schedulerNow   = time.Now
	schedulerTimer = func(d time.Duration) (<-chan time.Time, func() bool) {
		t := time.NewTimer(d)
		return t.C, t.Stop
	}
	datesNeedingLoadFunc = func(ctx context.Context, s *Server, dates []string) ([]string, error) {
		if s.opStore == nil {
			return nil, errors.New("operation registry is not configured")
		}
		return s.opStore.DatesNeedingLoad(ctx, dates)
	}
	loadCompletedFunc = func(ctx context.Context, s *Server, date string) (bool, error) {
		if s.opStore == nil {
			return false, errors.New("operation registry is not configured")
		}
		return s.opStore.LoadCompleted(ctx, date)
	}
)

// sweepWindowDays — сколько последних дат (до вчера включительно) sweep догружает сам.
const sweepWindowDays = 7

// startScheduler запускает sweep при старте, в SCHEDULE_TIME (локальное время
// процесса, задается через TZ) и раз в operations.RetryInterval. sweep ставит в
// очередь незагруженные даты окна. Пустой SCHEDULE_TIME — планировщик выключен.
func (s *Server) startScheduler() error {
	if s.config.ScheduleTime == "" {
		s.logger.Info("Daily load scheduler disabled (SCHEDULE_TIME is empty)",
			"event", "scheduler_disabled",
		)
		return nil
	}
	at, err := time.Parse("15:04", s.config.ScheduleTime)
	if err != nil {
		return fmt.Errorf("parse SCHEDULE_TIME: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.stopScheduler = cancel

	now := schedulerNow()
	s.logger.Info("Daily load scheduler enabled",
		"schedule_time", s.config.ScheduleTime,
		"timezone", now.Location().String(),
		"next_run", nextScheduledRun(now, at.Hour(), at.Minute()),
		"event", "scheduler_enabled",
	)

	s.schedulerWg.Go(func() {
		for {
			current := schedulerNow()
			s.sweep(ctx, current, at.Hour(), at.Minute())
			next := nextScheduledRun(current, at.Hour(), at.Minute())
			fired, stop := schedulerTimer(min(next.Sub(current), operations.RetryInterval))
			select {
			case <-ctx.Done():
				stop()
				return
			case <-fired:
			}
		}
	})
	return nil
}

// nextScheduledRun возвращает ближайший момент hour:minute строго после now.
func nextScheduledRun(now time.Time, hour, minute int) time.Time {
	next := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, now.Location())
	if !next.After(now) {
		next = time.Date(now.Year(), now.Month(), now.Day()+1, hour, minute, 0, 0, now.Location())
	}
	return next
}

// sweepDates — даты окна от новых к старым: от «сегодня − sweepWindowDays» до
// «вчера», причём «вчера» только после сегодняшнего SCHEDULE_TIME.
func sweepDates(now time.Time, hour, minute int) []string {
	first := 1
	if now.Before(time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, now.Location())) {
		first = 2
	}
	dates := make([]string, 0, sweepWindowDays)
	for back := first; back <= sweepWindowDays; back++ {
		dates = append(dates, time.Date(now.Year(), now.Month(), now.Day()-back, 0, 0, 0, 0, now.Location()).Format("2006-01-02"))
	}
	return dates
}

// sweep ставит в очередь даты окна, которые реестр операций считает незагруженными.
func (s *Server) sweep(ctx context.Context, now time.Time, hour, minute int) {
	due, err := datesNeedingLoadFunc(ctx, s, sweepDates(now, hour, minute))
	if err != nil {
		s.logger.Warn("Failed to check dates needing load, next sweep will retry",
			"error", err.Error(),
			"event", "scheduler_sweep_check_failed",
		)
		return
	}
	for _, date := range due {
		s.enqueueScheduledLoad(ctx, date)
	}
}

func (s *Server) enqueueScheduledLoad(ctx context.Context, date string) {
	requestID := fmt.Sprintf("sched_%d", time.Now().UnixNano())
	operationID := logger.NewOperationID()
	log := s.logger.WithRequestID(requestID).WithOperationID(operationID)

	item := &QueueItem{
		RequestID:     requestID,
		OperationID:   operationID,
		Date:          date,
		OperationType: OperationTypeLoad,
		Trigger:       TriggerSchedule,
		Logger:        log,
		CreatedAt:     time.Now(),
	}
	if err := s.enqueueLoad(ctx, item); err != nil {
		log.ErrorContext(ctx, "Failed to enqueue scheduled load",
			"log_kind", "operational",
			"date", date,
			"error", err.Error(),
			"event", "scheduler_enqueue_error",
		)
		return
	}
	log.InfoContext(ctx, "Scheduled load added to operation queue",
		"log_kind", "operational",
		"date", date,
		"event", "scheduler_load_enqueued",
	)
}
