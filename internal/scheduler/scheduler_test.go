package scheduler

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Edu963/kith/internal/store"
	"github.com/Edu963/kith/internal/store/sqlstore"
)

// fakeClock fires After channels when Advance moves past their deadline.
type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	waiters []waiter
}

type waiter struct {
	at time.Time
	ch chan time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	c.waiters = append(c.waiters, waiter{at: c.now.Add(d), ch: ch})
	return ch
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var keep []waiter
	for _, w := range c.waiters {
		if !w.at.After(c.now) {
			w.ch <- c.now
		} else {
			keep = append(keep, w)
		}
	}
	c.waiters = keep
	c.mu.Unlock()
}

func TestParse(t *testing.T) {
	ok := []string{"0 9 * * 1-5", "@daily", "@hourly", "@every 30m", "*/15 * * * *", "30 8 1 * *"}
	for _, e := range ok {
		if _, err := Parse(e, time.UTC); err != nil {
			t.Errorf("%q: %v", e, err)
		}
	}
	bad := map[string]string{
		"* * * * *": "too often", "*/5 * * * *": "too often", "0,5 9 * * *": "too often", "@every 1m": "too often",
		"CRON_TZ=Europe/Paris 0 9 * * *": "time zones", "nonsense": "invalid", "0 9 * *": "invalid",
	}
	for e, want := range bad {
		if _, err := Parse(e, time.UTC); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", e, err, want)
		}
	}
}

func TestFiresOnScheduleWithFakeClock(t *testing.T) {
	st, err := sqlstore.OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	paris, _ := time.LoadLocation("Europe/Paris")
	clock := &fakeClock{now: time.Date(2026, 12, 2, 7, 50, 0, 0, time.UTC)} // 08:50 Paris

	fired := make(chan store.Schedule, 10)
	s := New(st, paris, func(_ context.Context, sch store.Schedule) { fired <- sch }, clock, nil)
	id, _ := st.AddSchedule(ctx, store.Schedule{RoomID: "!r", Cron: "0 9 * * *", Task: "daily digest", CreatedBy: "@a"})
	if err := s.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if next := s.Next(id); !next.Equal(time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("next = %v (must be 09:00 Paris)", next)
	}
	go func() { _ = s.Run(ctx) }()
	time.Sleep(20 * time.Millisecond)

	clock.Advance(5 * time.Minute)
	expectNone(t, fired)
	clock.Advance(5 * time.Minute) // 09:00 Paris
	got := expectOne(t, fired)
	if got.Task != "daily digest" {
		t.Fatalf("fired %+v", got)
	}
	clock.Advance(time.Hour)
	expectNone(t, fired)
	clock.Advance(23 * time.Hour) // next day 09:00
	expectOne(t, fired)

	// Added schedules run; removed ones stop.
	id2, _ := st.AddSchedule(ctx, store.Schedule{RoomID: "!r", Cron: "@hourly", Task: "hourly", CreatedBy: "@a"})
	sch2 := store.Schedule{ID: id2, RoomID: "!r", Cron: "@hourly", Task: "hourly"}
	if err := s.Add(sch2); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	clock.Advance(time.Hour)
	if expectOne(t, fired).Task != "hourly" {
		t.Fatal("hourly schedule did not fire")
	}
	s.Remove(id2)
	time.Sleep(20 * time.Millisecond)
	clock.Advance(time.Hour)
	expectNone(t, fired)

	list, _ := st.ListSchedules(ctx, "!r")
	for _, l := range list {
		if l.ID == id && l.LastRunAt.IsZero() {
			t.Fatal("last run not recorded")
		}
	}
}

func expectOne(t *testing.T, ch chan store.Schedule) store.Schedule {
	t.Helper()
	select {
	case s := <-ch:
		return s
	case <-time.After(2 * time.Second):
		t.Fatal("schedule did not fire")
		return store.Schedule{}
	}
}

func expectNone(t *testing.T, ch chan store.Schedule) {
	t.Helper()
	select {
	case s := <-ch:
		t.Fatalf("unexpected run %+v", s)
	case <-time.After(50 * time.Millisecond):
	}
}
