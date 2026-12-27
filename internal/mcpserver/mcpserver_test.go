package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/subpathdev/heating-control/internal/api"
	"github.com/subpathdev/heating-control/internal/controller"
)

var update = flag.Bool("update", false, "write the tools/list snapshot")

var clock = time.Date(2027, 1, 2, 8, 0, 0, 0, time.FixedZone("CET", 3600))

// fakeRooms records calls; err, if set, is returned by every change.
type fakeRooms struct {
	rooms []controller.RoomStatus
	calls []string
	err   error
}

func (f *fakeRooms) Rooms() []controller.RoomStatus { return f.rooms }
func (f *fakeRooms) Limits() (float64, float64)     { return 10, 25 }
func (f *fakeRooms) record(format string, a ...any) error {
	f.calls = append(f.calls, fmt.Sprintf(format, a...))
	return f.err
}
func (f *fakeRooms) SetTarget(id string, target float64) error {
	return f.record("target %s %v", id, target)
}
func (f *fakeRooms) StartAiring(id string, d time.Duration) error {
	return f.record("airing %s %v", id, d)
}
func (f *fakeRooms) StopAiring(id string) error { return f.record("stop %s", id) }
func (f *fakeRooms) StartAway(until time.Time, target float64) error {
	return f.record("away %s %v", until.UTC().Format(time.RFC3339), target)
}
func (f *fakeRooms) EndAway() error { return f.record("end away") }

type broker struct{ err error }

func (b broker) Check(context.Context) error { return b.err }

func newFake() *fakeRooms {
	temp, target, before := 19.5, 17.0, 21.0
	until := clock.Add(48 * time.Hour)
	seen := clock.Add(-time.Minute)
	return &fakeRooms{rooms: []controller.RoomStatus{
		{
			ID: "office", Label: "Office", Temperature: &temp, Target: &target,
			TargetState: controller.TargetApplied, Mode: controller.ModeHeat, Heating: true,
			AiringState: controller.AiringNone, LastSeen: &seen,
			AwayUntil: &until, AwayTarget: &target, AwayRestoreTarget: &before,
		},
		{ID: "bath-room", Label: "Bathroom", TargetState: controller.TargetApplied, AiringState: controller.AiringNone},
	}}
}

func session(t *testing.T, r Rooms) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := NewServer(r, broker{}, func() time.Time { return clock }, "test").Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return err.Error(), true
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String(), res.IsError
}

// TestToolsMatchSnapshot keeps api/mcp-tools.json equal to what tools/list
// returns. The file is the API definition the lab catalog shows, so a change to
// a tool's name, description or schema shows up as a diff in review.
func TestToolsMatchSnapshot(t *testing.T) {
	res, err := session(t, newFake()).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(res.Tools, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.Join("..", "..", "api", "mcp-tools.json")
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("tools/list differs from %s. If the change is intended, run\n\tgo test ./internal/mcpserver -run TestToolsMatchSnapshot -update\nand review the diff.\ngot:\n%s", path, got)
	}
}

func TestListRooms(t *testing.T) {
	out, isErr := call(t, session(t, newFake()), "list_rooms", nil)
	if isErr {
		t.Fatal(out)
	}
	var got stateResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if got.Now != "2027-01-02T07:00:00Z" || !got.Connected || got.MaxTarget != 25 || len(got.Rooms) != 2 {
		t.Fatalf("%+v", got)
	}
	if got.Away == nil || got.Away.Target != 17 || got.Away.Until != "2027-01-04T07:00:00Z" {
		t.Fatalf("away %+v", got.Away)
	}
	office, bath := got.Rooms[0], got.Rooms[1]
	if office.Name != "Office" || *office.Temperature != 19.5 || *office.TargetAfterAway != 21 || office.Mode != "heat" || office.LastSeen == "" {
		t.Errorf("office %+v", office)
	}
	// A thermostat that hasn't reported has no made-up values.
	if bath.Temperature != nil || bath.Target != nil || bath.Mode != "unknown" || bath.LastSeen != "" {
		t.Errorf("bathroom %+v", bath)
	}
}

func TestChanges(t *testing.T) {
	for _, tc := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"set_target", map[string]any{"room": "office", "target": 21.5}, "target office 21.5"},
		{"start_airing", map[string]any{"room": "office", "minutes": 15}, "airing office 15m0s"},
		{"stop_airing", map[string]any{"room": "office"}, "stop office"},
		{"start_away", map[string]any{"until": "2027-01-05T17:00:00+01:00", "target": 16}, "away 2027-01-05T16:00:00Z 16"},
		{"end_away", nil, "end away"},
	} {
		f := newFake()
		out, isErr := call(t, session(t, f), tc.tool, tc.args)
		if isErr || len(f.calls) != 1 || f.calls[0] != tc.want || !strings.Contains(out, `"rooms"`) {
			t.Errorf("%s: error=%v calls=%v out=%s", tc.tool, isErr, f.calls, out)
		}
	}
}

func TestRejectedBeforeTheController(t *testing.T) {
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"start_airing", map[string]any{"room": "office", "minutes": 7}},
		{"start_away", map[string]any{"until": "tomorrow", "target": 16}},
		{"set_target", map[string]any{"room": "office"}},
	} {
		f := newFake()
		out, isErr := call(t, session(t, f), tc.tool, tc.args)
		if !isErr || len(f.calls) != 0 {
			t.Errorf("%s %v: error=%v calls=%v out=%s", tc.tool, tc.args, isErr, f.calls, out)
		}
	}
}

func TestErrors(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("%w: %q", controller.ErrUnknownRoom, "attic"), "the rooms are office, bath-room"},
		{controller.ErrTargetOutOfRange, "target out of range"},
		{controller.ErrNoKnownTarget, "known yet"},
		{fmt.Errorf("%w: disk /data is full", controller.ErrNotSaved), "nothing changed"},
		{errors.New("something internal"), "try again later"},
	} {
		f := newFake()
		f.err = tc.err
		out, isErr := call(t, session(t, f), "set_target", map[string]any{"room": "attic", "target": 20})
		if !isErr || !strings.Contains(out, tc.want) || strings.Contains(out, "/data") || strings.Contains(out, "internal") {
			t.Errorf("%v: error=%v %q", tc.err, isErr, out)
		}
	}
}

// The page and the tools offer the same airing lengths.
func TestAiringMinutesMatchTheAPI(t *testing.T) {
	for _, m := range controller.AiringMinutes() {
		if !api.StartAiringRequestMinutes(m).Valid() {
			t.Errorf("the API doesn't allow %d minutes", m)
		}
	}
}

func TestHandler(t *testing.T) {
	srv := httptest.NewServer(Handler(NewServer(newFake(), broker{}, time.Now, "test")))
	t.Cleanup(srv.Close)

	ctx := context.Background()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	if out, isErr := call(t, cs, "list_rooms", nil); isErr {
		t.Fatal(out)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/mcp", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", "https://evil.example")
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("request with Origin: %d", res.StatusCode)
	}
}
