package controller

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"
)

// memStore is a Store in memory. err makes every write fail.
type memStore struct {
	mu      sync.Mutex
	airings map[string]Airing
	aways   map[string]Away
	writes  int
	err     error
}

func newMemStore() *memStore {
	return &memStore{airings: map[string]Airing{}, aways: map[string]Away{}}
}

func (m *memStore) Aways(context.Context) ([]Away, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Collect(maps.Values(m.aways)), nil
}

func (m *memStore) SaveAway(_ context.Context, a Away) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.writes++
	m.aways[a.RoomID()] = a
	return nil
}

func (m *memStore) DeleteAway(_ context.Context, roomID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.writes++
	delete(m.aways, roomID)
	return nil
}

func (m *memStore) getAway(roomID string) (Away, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.aways[roomID]
	return a, ok
}

func (m *memStore) Airings(context.Context) ([]Airing, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Collect(maps.Values(m.airings)), nil
}

func (m *memStore) SaveAiring(_ context.Context, a Airing) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.writes++
	m.airings[a.RoomID()] = a
	return nil
}

func (m *memStore) DeleteAiring(_ context.Context, roomID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.writes++
	delete(m.airings, roomID)
	return nil
}

func (m *memStore) get(t *testing.T, roomID string) (Airing, bool) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.airings[roomID]
	return a, ok
}

func mustAiring(t *testing.T, until time.Time, mode Mode, held *float64) Airing {
	t.Helper()
	a, err := RestoreAiring("office", until, mode, held)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestRestoreAiringRejects(t *testing.T) {
	nan := 0.0
	nan /= nan
	tests := []struct {
		name   string
		roomID string
		mode   Mode
		held   *float64
	}{
		{"no room", "", ModeHeat, nil},
		{"mode off", "office", ModeOff, nil},
		{"mode unknown", "office", ModeUnknown, nil},
		{"target NaN", "office", ModeHeat, &nan},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := RestoreAiring(tt.roomID, time.Time{}, tt.mode, tt.held); err == nil {
				t.Error("want an error")
			}
		})
	}
}

func TestAiringIsSavedUntilTheRestoreIsConfirmed(t *testing.T) {
	h := newHarness(t)
	h.report("heat", 20)

	h.startAiring(15 * time.Minute)
	a, ok := h.store.get(t, "office")
	if !ok {
		t.Fatal("airing not saved when it started")
	}
	if until, ok := a.Until(); !ok || !until.Equal(h.now.Add(15*time.Minute)) {
		t.Fatalf("saved until = %v, %v", until, ok)
	}
	if a.RestoreMode() != ModeHeat {
		t.Fatalf("saved mode = %s", a.RestoreMode())
	}
	h.report("off", 7)

	h.setTarget(22)
	a, _ = h.store.get(t, "office")
	if target, ok := a.HeldTarget(); !ok || target != 22 {
		t.Fatalf("held target = %v, %v, want 22", target, ok)
	}

	h.advance(15 * time.Minute)
	a, ok = h.store.get(t, "office")
	if _, airing := a.Until(); !ok || airing {
		t.Fatal("ended airing not saved as restoring")
	}

	h.report("heat", 22)
	if _, ok := h.store.get(t, "office"); ok {
		t.Fatal("airing still saved after the restore was confirmed")
	}
}

func TestNothingIsSavedWithoutAiring(t *testing.T) {
	h := newHarness(t)
	h.report("heat", 20)
	h.setTarget(21)
	h.report("heat", 21)
	h.advance(time.Hour)
	if h.store.writes != 0 {
		t.Fatalf("%d writes without airing", h.store.writes)
	}
}

func TestChangeThatCantBeSavedIsNotMade(t *testing.T) {
	h := newHarness(t)
	h.report("heat", 20)
	h.store.err = errors.New("disk full")

	if err := h.c.StartAiring("office", time.Hour); !errors.Is(err, ErrNotSaved) {
		t.Fatalf("StartAiring = %v, want ErrNotSaved", err)
	}
	h.c.tick()
	h.wantKinds()
	if got := h.status().AiringState; got != AiringNone {
		t.Fatalf("state = %s, want none", got)
	}

	h.store.err = nil
	h.startAiring(time.Hour)
	h.report("off", 7)
	h.store.err = errors.New("disk full")
	if err := h.c.SetTarget("office", 23); !errors.Is(err, ErrNotSaved) {
		t.Fatalf("SetTarget = %v, want ErrNotSaved", err)
	}
	if got := h.target(); got != 20 {
		t.Fatalf("target = %v, want 20", got)
	}
	if err := h.c.StopAiring("office"); !errors.Is(err, ErrNotSaved) {
		t.Fatalf("StopAiring = %v, want ErrNotSaved", err)
	}
	if got := h.status().AiringState; got != AiringActive {
		t.Fatalf("state = %s, want active", got)
	}
}

// When the end of airing can't be saved, it still ends: the thermostat must not
// stay off. The store catches up later.
func TestFailedSaveDoesntStopTheRestore(t *testing.T) {
	h := newHarness(t)
	h.report("heat", 20)
	h.startAiring(15 * time.Minute)
	h.report("off", 7)

	h.store.err = errors.New("disk full")
	h.advance(15 * time.Minute)
	h.wantKinds("off", "restore")
	if a, _ := h.store.get(t, "office"); func() bool { _, ok := a.Until(); return !ok }() {
		t.Fatal("restoring saved although the store fails")
	}

	h.store.err = nil
	h.advance(tickInterval)
	a, ok := h.store.get(t, "office")
	if _, airing := a.Until(); !ok || airing {
		t.Fatal("restoring not saved once the store works again")
	}
}

func TestAiringCarriesOnAfterARestart(t *testing.T) {
	store := newMemStore()
	now := time.Unix(5000, 0)
	store.airings["office"] = mustAiring(t, now.Add(10*time.Minute), ModeAuto, nil)

	h := restartHarness(t, store, now)
	if got := h.status().AiringState; got != AiringStarting {
		t.Fatalf("state = %s, want starting", got)
	}
	h.report("heat", 20)
	h.wantKinds("off")
	h.report("off", 7)
	if got := h.status().AiringState; got != AiringActive {
		t.Fatalf("state = %s, want active", got)
	}

	h.advance(10 * time.Minute)
	h.wantKinds("off", "restore")
	if got := *h.f.sent[1].Mode; got != ModeAuto {
		t.Fatalf("restored mode %s, want auto", got)
	}
	// The restart forgot the target from before, and the thermostat brings back
	// its own setpoint with the mode.
	if h.f.sent[1].Target != nil {
		t.Fatalf("restore sent target %v, want none", *h.f.sent[1].Target)
	}
	h.advance(retryInterval)
	h.report("auto", 20)
	if got := h.status().AiringState; got != AiringNone {
		t.Fatalf("state = %s, want none", got)
	}
	if _, ok := store.get(t, "office"); ok {
		t.Fatal("airing still saved")
	}
}

func TestAiringThatEndedDuringARestartRestoresAtOnce(t *testing.T) {
	store := newMemStore()
	now := time.Unix(5000, 0)
	held := 21.5
	store.airings["office"] = mustAiring(t, now.Add(-time.Hour), ModeHeat, &held)

	h := restartHarness(t, store, now)
	h.c.tick()
	h.wantKinds("restore")
	if got := *h.f.sent[0].Target; got != 21.5 {
		t.Fatalf("restored target %v, want 21.5", got)
	}
	h.advance(retryInterval)
	h.report("heat", 21.5)
	if got := h.status().AiringState; got != AiringNone {
		t.Fatalf("state = %s, want none", got)
	}
}

func TestRestoringCarriesOnAfterARestart(t *testing.T) {
	store := newMemStore()
	store.airings["office"] = mustAiring(t, time.Time{}, ModeHeat, nil)

	h := restartHarness(t, store, time.Unix(5000, 0))
	if got := h.status().AiringState; got != AiringRestoring {
		t.Fatalf("state = %s, want restoring", got)
	}
	h.c.tick()
	h.wantKinds("restore")
	if h.store.writes != 0 {
		t.Fatalf("%d writes for an unchanged airing", h.store.writes)
	}
}

func TestSavedAiringOutsideTheConfigIsTrimmed(t *testing.T) {
	store := newMemStore()
	now := time.Unix(5000, 0)
	tooHot := 30.0
	store.airings["office"] = mustAiring(t, now.Add(time.Hour), ModeHeat, &tooHot)
	gone, err := RestoreAiring("attic", now.Add(time.Hour), ModeHeat, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.airings["attic"] = gone

	h := restartHarness(t, store, now)
	if s := h.status(); s.AiringState != AiringStarting || s.Target != nil {
		t.Fatalf("status = %+v, want airing without a target", s)
	}
	h.c.tick()
	if a, _ := store.get(t, "office"); func() bool { _, ok := a.HeldTarget(); return ok }() {
		t.Fatal("store still has the out-of-range target")
	}
	if _, ok := store.get(t, "attic"); !ok {
		t.Fatal("airing of an unknown room was deleted")
	}
}
