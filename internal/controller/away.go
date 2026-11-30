package controller

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"
)

// maxAway is how far ahead away may end.
const maxAway = 30 * 24 * time.Hour

// ErrAwayUntil is returned for an end of away that isn't in the future or is
// more than 30 days ahead.
var ErrAwayUntil = errors.New("away must end in the future and within 30 days")

// ErrNoKnownTarget is returned when away starts before any room's target is
// known, so there would be nothing to bring back.
var ErrNoKnownTarget = errors.New("no room's target is known yet")

// AwayStore keeps each room's part of away, so the old targets come back even
// after a restart.
type AwayStore interface {
	// Aways returns every saved away.
	Aways(ctx context.Context) ([]Away, error)
	// SaveAway replaces the room's saved away. It returns once it is durable.
	SaveAway(ctx context.Context, a Away) error
	// DeleteAway removes the room's saved away, if there is one.
	DeleteAway(ctx context.Context, roomID string) error
}

// Store is everything the controller saves.
type Store interface {
	AiringStore
	AwayStore
}

// Away is a room's part of away: the target it has until away ends, and the
// target it gets back then.
type Away interface {
	RoomID() string
	// Until is when away ends. ok is false once it has ended and the room is
	// waiting for its thermostat to confirm the target from before.
	Until() (until time.Time, ok bool)
	// Target is the away target.
	Target() float64
	// RestoreTarget is the target from before away.
	RestoreTarget() float64
}

// RestoreAway recreates a saved away. until is the zero time once away has
// ended.
func RestoreAway(roomID string, until time.Time, target, restoreTarget float64) (Away, error) {
	if roomID == "" {
		return nil, errors.New("away: room id is empty")
	}
	for _, t := range []float64{target, restoreTarget} {
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return nil, fmt.Errorf("away: %v isn't a temperature", t)
		}
	}
	return away{roomID: roomID, until: until.UTC(), target: target, restoreTarget: restoreTarget}, nil
}

// away is comparable with ==, because until is always UTC.
type away struct {
	roomID        string
	until         time.Time
	target        float64
	restoreTarget float64
}

func (a away) RoomID() string           { return a.roomID }
func (a away) Until() (time.Time, bool) { return a.until, !a.until.IsZero() }
func (a away) Target() float64          { return a.target }
func (a away) RestoreTarget() float64   { return a.restoreTarget }

// StartAway gives every room with a known target the away target until until,
// and remembers its target to bring back then. Called during away, it sets a
// new end time and target and keeps the remembered targets. Rooms are changed
// together: if one can't be saved, none is.
func (c *Controller) StartAway(until time.Time, target float64) error {
	if !c.inRange(target) {
		return fmt.Errorf("%w: %v is not within %v..%v", ErrTargetOutOfRange, target, c.min, c.max)
	}
	target = math.Round(target*2) / 2
	return c.changeAll(func(now time.Time) error {
		if !until.After(now) || until.After(now.Add(maxAway)) {
			return ErrAwayUntil
		}
		started := false
		for _, r := range c.rooms {
			if r.startAway(until.UTC(), target) {
				started = true
			}
		}
		if !started {
			return ErrNoKnownTarget
		}
		return nil
	})
}

// EndAway ends away now: every room still at the away target gets its target
// from before. Without away it does nothing.
func (c *Controller) EndAway() error {
	return c.changeAll(func(now time.Time) error {
		for _, r := range c.rooms {
			if r.awayUntil != nil {
				r.endAway()
			}
		}
		return nil
	})
}

// startAway lowers the room to target until until. It reports false if the room
// can't take part because its target isn't known.
func (r *room) startAway(until time.Time, target float64) bool {
	if !r.inAway {
		if r.target == nil {
			return false
		}
		r.inAway = true
		r.awayRestoreTarget = *r.target
	}
	if r.target == nil || *r.target != target {
		r.setTarget(target)
	}
	r.awayUntil = &until
	r.awayTarget = target
	return true
}

// endAway brings the target from before back, unless someone changed the target
// during away. Without a known target it waits: comparing needs one.
func (r *room) endAway() {
	if r.target == nil {
		return
	}
	r.awayUntil = nil
	if *r.target != r.awayTarget {
		r.inAway = false
		return
	}
	if r.awayRestoreTarget == r.awayTarget {
		r.inAway = false
		return
	}
	r.setTarget(r.awayRestoreTarget)
}

// awayRestoring reports whether away has ended and the target from before isn't
// confirmed yet. Such a target is never given up, like the end of airing.
func (r *room) awayRestoring() bool {
	return r.inAway && r.awayUntil == nil
}

// advanceAway applies what time and confirmations change about away.
func (r *room) advanceAway(now time.Time) {
	if r.awayUntil != nil && !now.Before(*r.awayUntil) {
		r.endAway()
	}
	if r.awayRestoring() && !r.targetDirty {
		r.inAway = false
	}
}

// pendingAway returns what of the room's away must survive a restart, or false
// if nothing must.
func (r *room) pendingAway() (away, bool) {
	if !r.inAway {
		return away{}, false
	}
	a := away{roomID: r.cfg.ID, target: r.awayTarget, restoreTarget: r.awayRestoreTarget}
	if r.awayUntil != nil {
		a.until = r.awayUntil.UTC()
	}
	return a, true
}

// resumeAway carries on with an away saved before a restart. During away the
// thermostat reports the target. Once it has ended, the target from before is
// sent again until the thermostat confirms it.
func (r *room) resumeAway(a Away) {
	r.inAway = true
	r.awayTarget = a.Target()
	r.awayRestoreTarget = a.RestoreTarget()
	if until, ok := a.Until(); ok {
		r.awayUntil = &until
		return
	}
	// A target held for airing wins: it was chosen later.
	if !r.targetDirty {
		target := a.RestoreTarget()
		r.target = &target
		r.targetDirty = true
	}
}

// awayOf returns a as the comparable struct the controller keeps.
func awayOf(a Away) away {
	until, _ := a.Until()
	return away{roomID: a.RoomID(), until: until.UTC(), target: a.Target(), restoreTarget: a.RestoreTarget()}
}
