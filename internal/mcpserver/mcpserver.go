// Package mcpserver exposes the rooms as MCP tools over Streamable HTTP. It
// only turns tool calls into calls on Rooms and the rooms' state into results;
// the rules are the controller's.
//
// The endpoint has no login of its own. It listens on its own port, which only
// a gateway that authenticates callers may publish.
package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/subpathdev/heating-control/internal/controller"
)

// Broker says whether the thermostats can be reached; nil means they can.
type Broker interface {
	Check(ctx context.Context) error
}

// Rooms is what the tools read and change; controller.Controller implements it.
type Rooms interface {
	Reader
	Targets
	Airing
	Away
}

// Reader reads the rooms' state.
type Reader interface {
	Rooms() []controller.RoomStatus
	Limits() (min, max float64)
}

// Targets changes a room's target.
type Targets interface {
	SetTarget(id string, target float64) error
}

// Airing starts and ends airing.
type Airing interface {
	StartAiring(id string, d time.Duration) error
	StopAiring(id string) error
}

// Away lowers all rooms until a time.
type Away interface {
	StartAway(until time.Time, target float64) error
	EndAway() error
}

const (
	instructions = "Reads and controls the heating of the user's flat: one thermostat per room. " +
		"Call list_rooms first: it gives the room ids, temperatures, the allowed target range and the current time. " +
		"A change is accepted at once but reaches the thermostat a little later, so report it as sent, not as done, " +
		"unless the room's target_state is applied. " +
		"Use set_target for a room's temperature, start_airing when a window is open, and start_away when the user leaves for a longer time."
	// maxBody is far more than any call needs.
	maxBody = 16 << 10
	// notSaved is what a caller sees when a change couldn't be saved.
	notSaved = "the server couldn't save the change, so nothing changed; try again later"
)

// errFailed stands for every failure the caller can't act on; the details go to
// the log only.
var errFailed = errors.New("the heating service failed, try again later")

// server holds what the tool handlers need.
type server struct {
	rooms  Rooms
	broker Broker
	now    func() time.Time
}

// NewServer returns an MCP server with the heating tools. now is the clock
// list_rooms reports.
func NewServer(rooms Rooms, broker Broker, now func() time.Time, version string) *mcp.Server {
	s := mcp.NewServer(
		&mcp.Implementation{Name: "heating-control", Title: "Heating", Version: version},
		&mcp.ServerOptions{Instructions: instructions},
	)
	t := server{rooms: rooms, broker: broker, now: now}
	reads := &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(false)}
	sets := &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: ptr(false), OpenWorldHint: ptr(false)}
	// Each call moves the end of airing further out.
	restarts := &mcp.ToolAnnotations{DestructiveHint: ptr(false), OpenWorldHint: ptr(false)}

	mcp.AddTool(s, &mcp.Tool{Name: "list_rooms", Title: "List rooms", Annotations: reads,
		Description: "List every room with its temperature, target, whether it is heating, airing and away state, " +
			"and whether the service is connected to the thermostats. Temperatures are in °C, times are RFC 3339 in UTC."}, t.listRooms)
	mcp.AddTool(s, &mcp.Tool{Name: "set_target", Title: "Set target temperature", Annotations: sets,
		Description: "Set one room's target temperature in °C, within min_target and max_target from list_rooms, rounded to 0.5. " +
			"While the room is airing or its thermostat is off, the target is held and applied later."}, t.setTarget)
	mcp.AddTool(s, &mcp.Tool{Name: "start_airing", Title: "Start airing", Annotations: restarts, InputSchema: startAiringSchema(),
		Description: "Stop heating one room because a window is open. Heating comes back by itself after the given minutes " +
			"with the mode and target from before. Calling it again during airing sets a new end time."}, t.startAiring)
	mcp.AddTool(s, &mcp.Tool{Name: "stop_airing", Title: "Heat again", Annotations: sets,
		Description: "End airing of one room now and heat again. It also turns a thermostat that is off back on. Otherwise it does nothing."}, t.stopAiring)
	mcp.AddTool(s, &mcp.Tool{Name: "start_away", Title: "Start away", Annotations: sets,
		Description: "Lower every room to one target until a time, at most 30 days ahead; then each room gets its old target back. " +
			"Calling it again during away sets a new end and target."}, t.startAway)
	mcp.AddTool(s, &mcp.Tool{Name: "end_away", Title: "End away", Annotations: sets,
		Description: "End away now and bring back the targets from before. Without away it does nothing."}, t.endAway)
	return s
}

// Handler serves s at /mcp. It is stateless, so a restart of the service loses
// no client session.
//
// Requests with an Origin header are refused: they come from a web page, which
// has no business here, also not one that reaches this port by DNS rebinding.
func Handler(s *mcp.Server) http.Handler {
	streamable := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: maxBody},
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "" {
			http.Error(w, "requests from web pages are not allowed", http.StatusForbidden)
			return
		}
		streamable.ServeHTTP(w, r)
	})
	return mux
}

type noArgs struct{}

type roomArgs struct {
	Room string `json:"room" jsonschema:"Room id from list_rooms, e.g. 'office'."`
}

type setTargetArgs struct {
	Room   string  `json:"room" jsonschema:"Room id from list_rooms, e.g. 'office'."`
	Target float64 `json:"target" jsonschema:"New target temperature in °C."`
}

type startAiringArgs struct {
	Room    string `json:"room" jsonschema:"Room id from list_rooms, e.g. 'office'."`
	Minutes int    `json:"minutes" jsonschema:"How long to air."`
}

type startAwayArgs struct {
	Until  string  `json:"until" jsonschema:"When the old targets come back, RFC 3339 with offset, e.g. 2027-01-05T17:00:00+01:00."`
	Target float64 `json:"target" jsonschema:"Target temperature in °C for all rooms while away."`
}

// startAiringSchema limits minutes to the lengths the controller offers.
func startAiringSchema() *jsonschema.Schema {
	s, err := jsonschema.For[startAiringArgs](nil)
	if err != nil {
		panic(err)
	}
	for _, m := range controller.AiringMinutes() {
		s.Properties["minutes"].Enum = append(s.Properties["minutes"].Enum, m)
	}
	return s
}

func (t server) listRooms(ctx context.Context, _ *mcp.CallToolRequest, _ noArgs) (*mcp.CallToolResult, stateResult, error) {
	return nil, t.state(ctx), nil
}

func (t server) setTarget(ctx context.Context, _ *mcp.CallToolRequest, in setTargetArgs) (*mcp.CallToolResult, stateResult, error) {
	return t.changed(ctx, fmt.Sprintf("set_target room=%q target=%v", in.Room, in.Target),
		t.rooms.SetTarget(in.Room, in.Target))
}

func (t server) startAiring(ctx context.Context, _ *mcp.CallToolRequest, in startAiringArgs) (*mcp.CallToolResult, stateResult, error) {
	if !slices.Contains(controller.AiringMinutes(), in.Minutes) {
		return nil, stateResult{}, fmt.Errorf("minutes must be one of %v", controller.AiringMinutes())
	}
	return t.changed(ctx, fmt.Sprintf("start_airing room=%q minutes=%d", in.Room, in.Minutes),
		t.rooms.StartAiring(in.Room, time.Duration(in.Minutes)*time.Minute))
}

func (t server) stopAiring(ctx context.Context, _ *mcp.CallToolRequest, in roomArgs) (*mcp.CallToolResult, stateResult, error) {
	return t.changed(ctx, fmt.Sprintf("stop_airing room=%q", in.Room), t.rooms.StopAiring(in.Room))
}

func (t server) startAway(ctx context.Context, _ *mcp.CallToolRequest, in startAwayArgs) (*mcp.CallToolResult, stateResult, error) {
	until, err := time.Parse(time.RFC3339, in.Until)
	if err != nil {
		return nil, stateResult{}, fmt.Errorf("until %q must be RFC 3339 with offset, e.g. 2027-01-05T17:00:00+01:00", in.Until)
	}
	return t.changed(ctx, fmt.Sprintf("start_away until=%s target=%v", until.Format(time.RFC3339), in.Target),
		t.rooms.StartAway(until, in.Target))
}

func (t server) endAway(ctx context.Context, _ *mcp.CallToolRequest, _ noArgs) (*mcp.CallToolResult, stateResult, error) {
	return t.changed(ctx, "end_away", t.rooms.EndAway())
}

// changed answers a change with the state after it, or with the error the
// caller may see.
func (t server) changed(ctx context.Context, what string, err error) (*mcp.CallToolResult, stateResult, error) {
	switch {
	case err == nil:
		log.Printf("mcp: %s", what)
		return nil, t.state(ctx), nil
	case errors.Is(err, controller.ErrUnknownRoom):
		return nil, stateResult{}, fmt.Errorf("%w; the rooms are %s", err, t.roomIDs())
	case errors.Is(err, controller.ErrTargetOutOfRange),
		errors.Is(err, controller.ErrAwayUntil),
		errors.Is(err, controller.ErrNoKnownTarget):
		return nil, stateResult{}, err
	case errors.Is(err, controller.ErrNotSaved):
		log.Printf("mcp: %s: %v", what, err)
		return nil, stateResult{}, errors.New(notSaved)
	default:
		log.Printf("mcp: %s: %v", what, err)
		return nil, stateResult{}, errFailed
	}
}

func (t server) roomIDs() string {
	var ids []string
	for _, r := range t.rooms.Rooms() {
		ids = append(ids, r.ID)
	}
	return strings.Join(ids, ", ")
}

func ptr[T any](v T) *T { return &v }
