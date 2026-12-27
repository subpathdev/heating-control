package mcpserver

import (
	"context"
	"time"

	"github.com/subpathdev/heating-control/internal/controller"
)

// The types of this file are the results the tools return. They are separate
// from the controller's, so a change there doesn't silently change the tools.

type stateResult struct {
	Now       string  `json:"now" jsonschema:"The current time."`
	Connected bool    `json:"connected" jsonschema:"Whether the service reaches the thermostats. If false, values may be old and nothing can be sent."`
	MinTarget float64 `json:"min_target" jsonschema:"Lowest target allowed, in °C."`
	MaxTarget float64 `json:"max_target" jsonschema:"Highest target allowed, in °C."`
	// Away is left out without one.
	Away  *awayResult  `json:"away,omitempty" jsonschema:"The current away, if any."`
	Rooms []roomResult `json:"rooms"`
}

type awayResult struct {
	Until  string  `json:"until" jsonschema:"When the rooms get their targets back."`
	Target float64 `json:"target"`
}

type roomResult struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Temperature *float64 `json:"temperature,omitempty" jsonschema:"Room temperature in °C, left out until reported."`
	Target      *float64 `json:"target,omitempty" jsonschema:"Chosen target in °C, left out until known."`
	TargetState string   `json:"target_state" jsonschema:"applied: the thermostat confirmed it. sending: on its way. held: waits until the thermostat can take it. failed: never confirmed, target shows what the thermostat reports."`
	Mode        string   `json:"mode" jsonschema:"Thermostat mode: heat, auto, off, or unknown if it hasn't reported."`
	Heating     bool     `json:"heating" jsonschema:"Whether the thermostat calls for heat right now."`
	Airing      string   `json:"airing" jsonschema:"none, starting (off not confirmed yet), active, or restoring (ended, heating not confirmed yet)."`
	AiringUntil string   `json:"airing_until,omitempty" jsonschema:"When airing ends."`
	// TargetAfterAway is set for a room that is part of away.
	TargetAfterAway *float64 `json:"target_after_away,omitempty" jsonschema:"Target the room gets back when away ends; set while it is part of away."`
	LastSeen        string   `json:"last_seen,omitempty" jsonschema:"When the thermostat last reported."`
	CommandFailed   bool     `json:"command_failed" jsonschema:"The thermostat hasn't confirmed a command for minutes; the service keeps trying."`
}

func (t server) state(ctx context.Context) stateResult {
	statuses := t.rooms.Rooms()
	min, max := t.rooms.Limits()
	out := stateResult{
		Now:       stamp(t.now()),
		Connected: t.broker.Check(ctx) == nil,
		MinTarget: min,
		MaxTarget: max,
		Rooms:     make([]roomResult, 0, len(statuses)),
	}
	for _, r := range statuses {
		if out.Away == nil && r.AwayUntil != nil && r.AwayTarget != nil {
			out.Away = &awayResult{Until: stamp(*r.AwayUntil), Target: *r.AwayTarget}
		}
		out.Rooms = append(out.Rooms, toRoom(r))
	}
	return out
}

func toRoom(r controller.RoomStatus) roomResult {
	out := roomResult{
		ID:              r.ID,
		Name:            r.Label,
		Temperature:     r.Temperature,
		Target:          r.Target,
		TargetState:     string(r.TargetState),
		Mode:            string(r.Mode),
		Heating:         r.Heating,
		Airing:          string(r.AiringState),
		TargetAfterAway: r.AwayRestoreTarget,
		CommandFailed:   r.CommandFailed,
	}
	if r.Mode == controller.ModeUnknown {
		out.Mode = "unknown"
	}
	if r.AiringUntil != nil {
		out.AiringUntil = stamp(*r.AiringUntil)
	}
	if r.LastSeen != nil {
		out.LastSeen = stamp(*r.LastSeen)
	}
	return out
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }
