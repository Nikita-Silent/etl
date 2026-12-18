package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/user/go-frontol-loader/pkg/logger"
)

var (
	schedulerNow   = time.Now
	schedulerTimer = func(d time.Duration) (<-chan time.Time, func() bool) {
		t := time.NewTimer(d)
		return t.C, t.Stop
	}
	hasCompletedLoadFunc = func(ctx context.Context, s *Server, date string) (bool, error) {
		if s.opStore == nil {
			return false, errors.New("operation registry is not configured")
		}
		return s.opStore.HasCompletedLoad(ctx, date)
	}
)

// startScheduler запускает ежедневную загрузку за вчера в SCHEDULE_TIME
// (локальное время процесса, задается через TZ). Пустой SCHEDULE_TIME — планировщик выключен.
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
		s.catchUpScheduledLoad(ctx, now, at.Hour(), at.Minute())
		for {
			current := schedulerNow()
			next := nextScheduledRun(current, at.Hour(), at.Minute())
			fired, stop := schedulerTimer(next.Sub(current))
			select {
			case <-ctx.Done():
				stop()
				return
			case <-fired:
				s.enqueueScheduledLoad(ctx, scheduledLoadDate(next))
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

// scheduledLoadDate — дата загрузки для запуска в момент runAt: предыдущий день.
func scheduledLoadDate(runAt time.Time) string {
	return runAt.AddDate(0, 0, -1).Format("2006-01-02")
}

// catchUpScheduledLoad догоняет пропущенный сегодняшний запуск: если сервер стартовал
// после SCHEDULE_TIME, а успешной загрузки за вчера нет, ставит ее в очередь сразу.
func (s *Server) catchUpScheduledLoad(ctx context.Context, now time.Time, hour, minute int) {
	todayRun := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, now.Location())
	if now.Before(todayRun) {
		return
	}
	date := scheduledLoadDate(todayRun)
	done, err := hasCompletedLoadFunc(ctx, s, date)
	if err != nil {
		// Загрузка идемпотентна, поэтому при сомнении лучше запустить лишний раз.
		s.logger.Warn("Failed to check previous scheduled load, running catch-up anyway",
			"date", date,
			"error", err.Error(),
			"event", "scheduler_catchup_check_failed",
		)
	} else if done {
		return
	}
	s.logger.Info("Scheduled load was missed today, running catch-up",
		"date", date,
		"event", "scheduler_catchup",
	)
	s.enqueueScheduledLoad(ctx, date)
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
			"log_kind", "loki_operational",
			"date", date,
			"error", err.Error(),
			"event", "scheduler_enqueue_error",
		)
		return
	}
	log.InfoContext(ctx, "Scheduled load added to operation queue",
		"log_kind", "loki_operational",
		"date", date,
		"event", "scheduler_load_enqueued",
	)
}
