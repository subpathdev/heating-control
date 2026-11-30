package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/subpathdev/heating-control/internal/config"
)

func (h *harness) startAway(d time.Duration, target float64) {
	h.t.Helper()
	if err := h.c.StartAway(h.now.Add(d), target); err != nil {
		h.t.Fatal(err)
	}
	h.c.tick()
}

func (h *harness) lastTarget() float64 {
	h.t.Helper()
	cmd := h.f.sent[len(h.f.sent)-1]
	if cmd.Target == nil {
		h.t.Fatalf("last command %s has no target", cmd.Kind())
	}
	return *cmd.Target
}

func TestAwayLowersAndBringsTheTargetBack(t *testing.T) {
	h := newHarness(t)
	h.report("heat", 21)

	h.startAway(48*time.Hour, 17)
	h.wantKinds("set_target")
	if got := h.lastTarget(); got != 17 {
		t.Fatalf("sent %v, want 17", got)
	}
	h.report("heat", 17)
	s := h.status()
	if s.AwayUntil == nil || !s.AwayUntil.Equal(h.now.Add(48*time.Hour)) || *s.AwayTarget != 17 || *s.AwayRestoreTarget != 21 {
		t.Fatalf("status = %+v", s)
	}
	a, ok := h.store.getAway("office")
	if !ok || a.RestoreTarget() != 21 || a.Target() != 17 {
		t.Fatalf("saved away = %+v, %v", a, ok)
	}

	h.advance(48*time.Hour - time.Second)
	h.wantKinds("set_target")
	h.advance(time.Second)
	h.wantKinds("set_target", "set_target")
	if got := h.lastTarget(); got != 21 {
		t.Fatalf("sent %v, want 21", got)
	}
	s = h.status()
	if s.AwayUntil != nil || s.AwayRestoreTarget == nil || s.TargetState != TargetSending {
		t.Fatalf("status = %+v, want restoring", s)
	}
	if a, _ := h.store.getAway("office"); func() bool { _, ok := a.Until(); return ok }() {
		t.Fatal("ended away not saved as restoring")
	}

	h.report("heat", 21)
	h.c.tick()
	if s := h.status(); s.AwayRestoreTarget != nil || s.TargetState != TargetApplied {
		t.Fatalf("status = %+v, want away over", s)
	}
	if _, ok := h.store.getAway("office"); ok {
		t.Fatal("away still saved after the target was confirmed")
	}
}

func TestAwayLeavesARoomChangedMeanwhileAlone(t *testing.T) {
	h := newHarness(t)
	h.report("heat", 21)
	h.startAway(time.Hour, 17)
	h.report("heat", 17)

	// Someone turns the knob.
	h.report("heat", 19)
	h.advance(time.Hour)
	h.wantKinds("set_target")
	if s := h.status(); s.AwayRestoreTarget != nil || *s.Target != 19 {
		t.Fatalf("status = %+v, want 19 and away over", s)
	}
	if _, ok := h.store.getAway("office"); ok {
		t.Fatal("away still saved")
	}
}

func TestAwayRestoreNeverGivesUp(t *testing.T) {
	h := newHarness(t)
	h.report("heat", 21)
	h.startAway(time.Hour, 17)
	h.report("heat", 17)
	h.advance(time.Hour)

	for range maxAttempts {
		h.advance(retryInterval)
	}
	s := h.status()
	if !s.CommandFailed || s.TargetState != TargetSending || *s.Target != 21 {
		t.Fatalf("status = %+v, want still sending 21 and a problem", s)
	}
	sent := len(h.f.sent)
	h.advance(slowRetryInterval)
	if len(h.f.sent) != sent+1 || h.lastTarget() != 21 {
		t.Fatalf("no slow retry: %v", h.f.kinds())
	}
	h.report("heat", 21)
	h.c.tick()
	if s := h.status(); s.CommandFailed || s.AwayRestoreTarget != nil {
		t.Fatalf("status = %+v, want done", s)
	}
}

func TestStartAwayRejects(t *testing.T) {
	h := newHarness(t)
	if err := h.c.StartAway(h.now.Add(time.Hour), 17); !errors.Is(err, ErrNoKnownTarget) {
		t.Fatalf("without a known target: %v, want ErrNoKnownTarget", err)
	}
	h.report("heat", 21)
	tests := []struct {
		name   string
		until  time.Time
		target float64
		want   error
	}{
		{"now", h.now, 17, ErrAwayUntil},
		{"past", h.now.Add(-time.Minute), 17, ErrAwayUntil},
		{"too far", h.now.Add(maxAway + time.Second), 17, ErrAwayUntil},
		{"too cold", h.now.Add(time.Hour), 5, ErrTargetOutOfRange},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := h.c.StartAway(tt.until, tt.target); !errors.Is(err, tt.want) {
				t.Fatalf("StartAway = %v, want %v", err, tt.want)
			}
			if s := h.status(); s.AwayRestoreTarget != nil || *s.Target != 21 {
				t.Fatalf("status = %+v, want unchanged", s)
			}
		})
	}
	if err := h.c.StartAway(h.now.Add(maxAway), 17); err != nil {
		t.Fatalf("exactly 30 days: %v", err)
	}
}

func TestAwayAgainKeepsTheTargetFromBefore(t *testing.T) {
	h := newHarness(t)
	h.report("heat", 21)
	h.startAway(time.Hour, 17)
	h.report("heat", 17)

	h.startAway(2*time.Hour, 16)
	if got := h.lastTarget(); got != 16 {
		t.Fatalf("sent %v, want 16", got)
	}
	h.report("heat", 16)
	if s := h.status(); *s.AwayRestoreTarget != 21 || *s.AwayTarget != 16 {
		t.Fatalf("status = %+v", s)
	}
	h.advance(2 * time.Hour)
	if got := h.lastTarget(); got != 21 {
		t.Fatalf("sent %v, want 21", got)
	}
}

func TestEndAwayBringsTheTargetBackNow(t *testing.T) {
	h := newHarness(t)
	h.report("heat", 21)
	h.startAway(time.Hour, 17)
	h.report("heat", 17)

	if err := h.c.EndAway(); err != nil {
		t.Fatal(err)
	}
	h.c.tick()
	if got := h.lastTarget(); got != 21 {
		t.Fatalf("sent %v, want 21", got)
	}
	if err := h.c.EndAway(); err != nil {
		t.Fatalf("ending again: %v", err)
	}
}

func TestStartAwayThatCantBeSavedChangesNothing(t *testing.T) {
	h := newHarness(t)
	h.report("heat", 21)
	h.store.err = errors.New("disk full")

	if err := h.c.StartAway(h.now.Add(time.Hour), 17); !errors.Is(err, ErrNotSaved) {
		t.Fatalf("StartAway = %v, want ErrNotSaved", err)
	}
	h.c.tick()
	h.wantKinds()
	if s := h.status(); s.AwayRestoreTarget != nil || *s.Target != 21 || s.TargetState != TargetApplied {
		t.Fatalf("status = %+v, want unchanged", s)
	}
}

func TestAwayDuringAiringWaitsForIt(t *testing.T) {
	h := newHarness(t)
	h.report("heat", 21)
	h.startAiring(30 * time.Minute)
	h.report("off", 7)

	h.startAway(10*time.Minute, 17)
	h.wantKinds("off")
	if s := h.status(); s.TargetState != TargetHeld || *s.Target != 17 {
		t.Fatalf("status = %+v", s)
	}

	// Away ends during airing, so airing brings back the target from before.
	h.advance(10 * time.Minute)
	h.wantKinds("off")
	h.advance(20 * time.Minute)
	h.wantKinds("off", "restore")
	if got := h.lastTarget(); got != 21 {
		t.Fatalf("restored %v, want 21", got)
	}
	h.report("heat", 21)
	h.c.tick()
	if s := h.status(); s.AwayRestoreTarget != nil || s.AiringState != AiringNone {
		t.Fatalf("status = %+v, want both over", s)
	}
}

func TestAwayCarriesOnAfterARestart(t *testing.T) {
	store := newMemStore()
	now := time.Unix(5000, 0)
	a, err := RestoreAway("office", now.Add(time.Hour), 17, 21)
	if err != nil {
		t.Fatal(err)
	}
	store.aways["office"] = a

	h := restartHarness(t, store, now)
	h.report("heat", 17)
	h.wantKinds()
	h.advance(time.Hour)
	if got := h.lastTarget(); got != 21 {
		t.Fatalf("sent %v, want 21", got)
	}
}

func TestAwayRestoreCarriesOnAfterARestart(t *testing.T) {
	store := newMemStore()
	a, err := RestoreAway("office", time.Time{}, 17, 30)
	if err != nil {
		t.Fatal(err)
	}
	store.aways["office"] = a

	h := restartHarness(t, store, time.Unix(5000, 0))
	h.report("heat", 17)
	// 30 is above the allowed 25 now, so the nearest allowed comes back.
	if got := h.lastTarget(); got != 25 {
		t.Fatalf("sent %v, want 25", got)
	}
	if a, _ := store.getAway("office"); a.RestoreTarget() != 25 {
		t.Fatalf("store has %v, want the adjusted 25", a.RestoreTarget())
	}
	h.report("heat", 25)
	h.c.tick()
	if _, ok := store.getAway("office"); ok {
		t.Fatal("away still saved")
	}
}

func TestAwaySkipsARoomWithoutAKnownTarget(t *testing.T) {
	f := &fakeThermostat{}
	c, err := New(context.Background(), &config.Config{
		MinTarget: 10,
		MaxTarget: 25,
		Rooms: []config.Room{
			{ID: "office", Label: "Office", TRV: "trv-office"},
			{ID: "bedroom", Label: "Bedroom", TRV: "trv-bedroom"},
		},
	}, f, newMemStore())
	if err != nil {
		t.Fatal(err)
	}
	c.HandleThermostatState("trv-office", state("heat", 21))
	if err := c.StartAway(time.Now().Add(time.Hour), 17); err != nil {
		t.Fatal(err)
	}
	rooms := c.Rooms()
	if rooms[0].AwayRestoreTarget == nil || rooms[1].AwayRestoreTarget != nil {
		t.Fatalf("rooms = %+v, want only the office away", rooms)
	}
}

func TestRestoreAwayRejects(t *testing.T) {
	nan := 0.0
	nan /= nan
	if _, err := RestoreAway("", time.Time{}, 17, 21); err == nil {
		t.Error("empty room: want an error")
	}
	if _, err := RestoreAway("office", time.Time{}, nan, 21); err == nil {
		t.Error("NaN: want an error")
	}
}
