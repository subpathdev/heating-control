package sqlite

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/subpathdev/heating-control/internal/config"
	"github.com/subpathdev/heating-control/internal/controller"
)

func open(t *testing.T, dir string) DB {
	t.Helper()
	d, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func airing(t *testing.T, room string, until time.Time, mode controller.Mode, held *float64) controller.Airing {
	t.Helper()
	a, err := controller.RestoreAiring(room, until, mode, held)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestAiringRoundTrip(t *testing.T) {
	ctx := context.Background()
	d := open(t, t.TempDir())
	defer func() { _ = d.Close() }()

	until := time.Date(2026, 12, 4, 17, 30, 0, 123456789, time.FixedZone("CET", 3600))
	held := 21.5
	tests := []controller.Airing{
		airing(t, "office", until, controller.ModeHeat, nil),
		airing(t, "bedroom", time.Time{}, controller.ModeAuto, &held),
	}
	for _, a := range tests {
		if err := d.SaveAiring(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	got, err := d.Airings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d airings, want 2", len(got))
	}
	// Ordered by room id.
	bedroom, office := got[0], got[1]
	if gotUntil, ok := office.Until(); !ok || !gotUntil.Equal(until) {
		t.Errorf("office until = %v, %v, want %v", gotUntil, ok, until)
	}
	if _, ok := office.HeldTarget(); ok || office.RestoreMode() != controller.ModeHeat {
		t.Errorf("office = %+v", office)
	}
	if _, ok := bedroom.Until(); ok {
		t.Error("bedroom has an end time, want restoring")
	}
	if target, ok := bedroom.HeldTarget(); !ok || target != 21.5 || bedroom.RestoreMode() != controller.ModeAuto {
		t.Errorf("bedroom = %+v", bedroom)
	}
}

func TestSaveReplacesAndDeleteRemoves(t *testing.T) {
	ctx := context.Background()
	d := open(t, t.TempDir())
	defer func() { _ = d.Close() }()

	until := time.Date(2026, 12, 4, 17, 0, 0, 0, time.UTC)
	if err := d.SaveAiring(ctx, airing(t, "office", until, controller.ModeHeat, nil)); err != nil {
		t.Fatal(err)
	}
	if err := d.SaveAiring(ctx, airing(t, "office", time.Time{}, controller.ModeHeat, nil)); err != nil {
		t.Fatal(err)
	}
	got, err := d.Airings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d airings, want 1", len(got))
	}
	if _, ok := got[0].Until(); ok {
		t.Fatal("save didn't replace the end time")
	}

	if err := d.DeleteAiring(ctx, "office"); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteAiring(ctx, "office"); err != nil {
		t.Fatalf("deleting twice: %v", err)
	}
	if got, err := d.Airings(ctx); err != nil || len(got) != 0 {
		t.Fatalf("Airings = %v, %v, want none", got, err)
	}
}

func TestOpenRefusesANewerSchema(t *testing.T) {
	dir := t.TempDir()
	d := open(t, dir)
	if _, err := d.(*db).sql.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), dir); err == nil {
		t.Fatal("want an error for a newer schema")
	}
}

func TestBackupIsAConsistentCopy(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	d := open(t, dir)
	defer func() { _ = d.Close() }()
	if err := d.SaveAiring(ctx, airing(t, "office", time.Time{}, controller.ModeHeat, nil)); err != nil {
		t.Fatal(err)
	}

	// Named like the database, so the copy opens as one.
	restoreDir := t.TempDir()
	path := filepath.Join(restoreDir, FileName)
	if err := d.Backup(ctx, path); err != nil {
		t.Fatal(err)
	}
	if err := d.Backup(ctx, path); err == nil {
		t.Fatal("backup overwrote an existing file")
	}

	restored := open(t, restoreDir)
	defer func() { _ = restored.Close() }()
	got, err := restored.Airings(ctx)
	if err != nil || len(got) != 1 || got[0].RoomID() != "office" {
		t.Fatalf("backup has %v, %v", got, err)
	}
}

// The end-to-end case: airing started before a restart ends on time after it.
func TestAiringSurvivesReopenAndTheRestoreFires(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := &config.Config{
		MinTarget: 10,
		MaxTarget: 25,
		Rooms:     []config.Room{{ID: "office", Label: "Office", TRV: "trv-office"}},
	}

	before := open(t, dir)
	first, err := controller.New(ctx, cfg, &recorder{}, before)
	if err != nil {
		t.Fatal(err)
	}
	first.HandleThermostatState("trv-office", report(controller.ModeHeat, 20))
	if err := first.StartAiring("office", 50*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := first.SetTarget("office", 22); err != nil {
		t.Fatal(err)
	}
	if err := before.Close(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)

	after := open(t, dir)
	defer func() { _ = after.Close() }()
	rec := &recorder{sent: make(chan controller.Command, 10)}
	second, err := controller.New(ctx, cfg, rec, after)
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		second.Run(runCtx)
		close(done)
	}()
	defer func() {
		cancel()
		<-done
	}()

	select {
	case cmd := <-rec.sent:
		if cmd.Kind() != "restore" || *cmd.Mode != controller.ModeHeat || cmd.Target == nil || *cmd.Target != 22 {
			t.Fatalf("sent %s, want restore to heat at 22", cmd.Kind())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no restore after the restart")
	}
	if got := second.Rooms()[0].AiringState; got != controller.AiringRestoring {
		t.Fatalf("state = %s, want restoring", got)
	}
}

type recorder struct {
	mu   sync.Mutex
	sent chan controller.Command
}

func (r *recorder) Apply(_ string, cmd controller.Command) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sent != nil {
		r.sent <- cmd
	}
	return nil
}

func report(mode controller.Mode, setpoint float64) controller.ThermostatState {
	return controller.ThermostatState{Mode: &mode, Setpoint: &setpoint}
}
