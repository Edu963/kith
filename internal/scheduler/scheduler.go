// Package scheduler runs "!agent schedule" tasks on cron schedules. Runs
// missed while kith was down are skipped, not caught up.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/Edu963/kith/internal/store"
)

// MinInterval is the shortest allowed gap between two runs of a schedule.
const MinInterval = 10 * time.Minute

// Clock abstracts time for tests.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Parse validates a 5-field cron expression or descriptor (@daily, @hourly,
// @weekly, @every 2h …) and enforces MinInterval.
func Parse(expr string, loc *time.Location) (cron.Schedule, error) {
	expr = strings.TrimSpace(expr)
	if strings.Contains(expr, "TZ=") {
		return nil, errors.New("time zones are set by the operator (scheduler.timezone), not in the expression")
	}
	s, err := cron.ParseStandard(expr)
	if err != nil {
		return nil, fmt.Errorf("invalid cron expression %q: %w", expr, err)
	}
	// Check the gap over the next several runs (catches "*/5 * * * *" and
	// irregular schedules like "0,5 9 * * *").
	t := time.Date(2026, 1, 5, 0, 0, 0, 0, loc)
	prev := s.Next(t)
	for range 50 {
		next := s.Next(prev)
		if next.IsZero() {
			break
		}
		if next.Sub(prev) < MinInterval {
			return nil, fmt.Errorf("runs too often: schedules must be at least %s apart", MinInterval)
		}
		prev = next
	}
	return s, nil
}

// RunFunc executes one scheduled task.
type RunFunc func(ctx context.Context, s store.Schedule)

// Scheduler fires due schedules.
type Scheduler struct {
	store store.Store
	run   RunFunc
	loc   *time.Location
	clock Clock
	log   *slog.Logger

	mu      sync.Mutex
	entries map[int64]*entry
	wake    chan struct{}
	wg      sync.WaitGroup
}

type entry struct {
	s     store.Schedule
	sched cron.Schedule
	next  time.Time
}

// New creates a scheduler. clock may be nil.
func New(st store.Store, loc *time.Location, run RunFunc, clock Clock, log *slog.Logger) *Scheduler {
	if clock == nil {
		clock = realClock{}
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if loc == nil {
		loc = time.UTC
	}
	return &Scheduler{store: st, run: run, loc: loc, clock: clock, log: log, entries: map[int64]*entry{}, wake: make(chan struct{}, 1)}
}

// Location is the zone cron expressions are evaluated in.
func (s *Scheduler) Location() *time.Location { return s.loc }

// Load reads every schedule from the store.
func (s *Scheduler) Load(ctx context.Context) error {
	all, err := s.store.ListSchedules(ctx, "")
	if err != nil {
		return err
	}
	for _, sch := range all {
		if err := s.Add(sch); err != nil {
			s.log.Warn("skipping invalid stored schedule", "schedule_id", sch.ID, "err", err)
		}
	}
	return nil
}

// Add registers a schedule already saved in the store.
func (s *Scheduler) Add(sch store.Schedule) error {
	parsed, err := Parse(sch.Cron, s.loc)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.entries[sch.ID] = &entry{s: sch, sched: parsed, next: parsed.Next(s.clock.Now().In(s.loc))}
	s.mu.Unlock()
	s.poke()
	return nil
}

// Remove unregisters a schedule.
func (s *Scheduler) Remove(id int64) {
	s.mu.Lock()
	delete(s.entries, id)
	s.mu.Unlock()
	s.poke()
}

// Next returns the next run time of a schedule (zero if unknown).
func (s *Scheduler) Next(id int64) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.entries[id]; ok {
		return e.next
	}
	return time.Time{}
}

func (s *Scheduler) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run fires schedules until ctx ends, then waits for running tasks.
func (s *Scheduler) Run(ctx context.Context) error {
	defer s.wg.Wait()
	for {
		now := s.clock.Now()
		wait := time.Minute
		s.mu.Lock()
		var due []store.Schedule
		for _, e := range s.entries {
			if !e.next.After(now) {
				due = append(due, e.s)
				e.next = e.sched.Next(now.In(s.loc))
			}
			if d := e.next.Sub(now); d < wait {
				wait = d
			}
		}
		s.mu.Unlock()
		for _, sch := range due {
			s.wg.Add(1)
			go func(sch store.Schedule) {
				defer s.wg.Done()
				if err := s.store.MarkScheduleRun(context.WithoutCancel(ctx), sch.ID, now); err != nil {
					s.log.Warn("mark schedule run", "schedule_id", sch.ID, "err", err)
				}
				s.run(ctx, sch)
			}(sch)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-s.wake:
		case <-s.clock.After(max(wait, 0)):
		}
	}
}
