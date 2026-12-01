package controller

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"
)

// ErrNotSaved is returned when a change couldn't be saved. The change is then
// not made, so a restart can't lose it.
var ErrNotSaved = errors.New("change not saved")

// AiringStore keeps each room's airing, so a restart doesn't leave a room off
// or forget to turn it back on.
type AiringStore interface {
	// Airings returns every saved airing.
	Airings(ctx context.Context) ([]Airing, error)
	// SaveAiring replaces the room's saved airing. It returns once the airing
	// is durable.
	SaveAiring(ctx context.Context, a Airing) error
	// DeleteAiring removes the room's saved airing, if there is one.
	DeleteAiring(ctx context.Context, roomID string) error
}

// Airing is what a room's airing needs to carry on after a restart: when it
// ends, what to go back to, and a target that waits for it to end.
type Airing interface {
	RoomID() string
	// Until is when airing ends. ok is false once it has ended and the room is
	// waiting for its thermostat to heat again.
	Until() (until time.Time, ok bool)
	// RestoreMode is the mode the thermostat goes back to.
	RestoreMode() Mode
	// HeldTarget is a target chosen during airing, applied when it ends.
	HeldTarget() (target float64, ok bool)
}

// RestoreAiring recreates a saved airing. until is the zero time once airing
// has ended, and heldTarget is nil without a held target.
func RestoreAiring(roomID string, until time.Time, restoreMode Mode, heldTarget *float64) (Airing, error) {
	if roomID == "" {
		return nil, errors.New("airing: room id is empty")
	}
	if restoreMode != ModeHeat && restoreMode != ModeAuto {
		return nil, fmt.Errorf("airing: can't restore mode %q", restoreMode)
	}
	a := airing{roomID: roomID, until: until.UTC(), restoreMode: restoreMode}
	if heldTarget != nil {
		if math.IsNaN(*heldTarget) || math.IsInf(*heldTarget, 0) {
			return nil, fmt.Errorf("airing: held target %v isn't a temperature", *heldTarget)
		}
		a.heldTarget, a.hasHeldTarget = *heldTarget, true
	}
	return a, nil
}

// airing is comparable with ==, because until is always UTC.
type airing struct {
	roomID        string
	until         time.Time
	restoreMode   Mode
	heldTarget    float64
	hasHeldTarget bool
}

func (a airing) RoomID() string              { return a.roomID }
func (a airing) Until() (time.Time, bool)    { return a.until, !a.until.IsZero() }
func (a airing) RestoreMode() Mode           { return a.restoreMode }
func (a airing) HeldTarget() (float64, bool) { return a.heldTarget, a.hasHeldTarget }

// airingOf returns a as the comparable struct the controller keeps.
func airingOf(a Airing) airing {
	until, _ := a.Until()
	target, held := a.HeldTarget()
	return airing{roomID: a.RoomID(), until: until.UTC(), restoreMode: a.RestoreMode(), heldTarget: target, hasHeldTarget: held}
}
