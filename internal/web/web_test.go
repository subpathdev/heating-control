package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/subpathdev/heating-control/internal/api"
	"github.com/subpathdev/heating-control/internal/controller"
)

type fakeRooms struct {
	id        string
	target    float64
	airing    time.Duration
	stops     int
	awayUntil time.Time
	awayEnds  int
	err       error
}

func (f *fakeRooms) Rooms() []controller.RoomStatus {
	until := time.Unix(1000, 0).UTC()
	awayUntil := time.Unix(90000, 0).UTC()
	awayTarget, restore := 17.0, 21.0
	return []controller.RoomStatus{
		{
			ID: "office", Label: "Office", Mode: controller.ModeOff,
			TargetState: controller.TargetHeld, AiringState: controller.AiringActive, AiringUntil: &until,
			AwayUntil: &awayUntil, AwayTarget: &awayTarget, AwayRestoreTarget: &restore,
		},
		{ID: "bedroom", Label: "Bedroom", TargetState: controller.TargetApplied, AiringState: controller.AiringNone},
	}
}
func (f *fakeRooms) Limits() (float64, float64) { return 10, 25 }
func (f *fakeRooms) SetTarget(id string, target float64) error {
	f.id, f.target = id, target
	return f.err
}
func (f *fakeRooms) StartAiring(id string, d time.Duration) error {
	f.id, f.airing = id, d
	return f.err
}
func (f *fakeRooms) StopAiring(id string) error {
	f.id = id
	f.stops++
	return f.err
}
func (f *fakeRooms) StartAway(until time.Time, target float64) error {
	f.awayUntil, f.target = until, target
	return f.err
}
func (f *fakeRooms) EndAway() error {
	f.awayEnds++
	return f.err
}

type fakeBroker struct{ err error }

func (fakeBroker) Name() string                  { return "fake" }
func (f fakeBroker) Check(context.Context) error { return f.err }

const testHost = "192.168.178.60:30081"

func handler(rooms Rooms) http.Handler {
	return Handler(rooms, fakeBroker{}, []string{"heating.example"})
}

func get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = testHost
	handler(&fakeRooms{}).ServeHTTP(rec, req)
	return rec
}

func post(t *testing.T, h http.Handler, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Host = testHost
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestPageIsServed(t *testing.T) {
	rec := get(t, "/")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<title>") {
		t.Fatalf("status %d, body %.60q", rec.Code, rec.Body.String())
	}
}

func TestPageCantBeFramed(t *testing.T) {
	for _, path := range []string{"/", "/api/rooms"} {
		rec := get(t, path)
		if got := rec.Header().Get("Content-Security-Policy"); got != "frame-ancestors 'none'" {
			t.Errorf("%s: Content-Security-Policy = %q", path, got)
		}
		if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("%s: X-Frame-Options = %q", path, got)
		}
	}
}

func TestHomeScreenFilesAreServed(t *testing.T) {
	page := get(t, "/").Body.String()
	for _, link := range []string{`rel="manifest" href="manifest.webmanifest"`, `rel="apple-touch-icon" href="apple-touch-icon.png"`} {
		if !strings.Contains(page, link) {
			t.Errorf("page has no %s", link)
		}
	}
	// Offline caching would show old values, and needs HTTPS anyway.
	if strings.Contains(page, "serviceWorker") {
		t.Error("page registers a service worker")
	}

	rec := get(t, "/manifest.webmanifest")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/manifest+json" {
		t.Errorf("Content-Type = %q", got)
	}
	var manifest struct {
		ID       string `json:"id"`
		StartURL string `json:"start_url"`
		Display  string `json:"display"`
		Icons    []struct {
			Src   string `json:"src"`
			Sizes string `json:"sizes"`
		} `json:"icons"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.ID != "/" || manifest.StartURL != "/" || manifest.Display != "standalone" {
		t.Errorf("manifest = %+v", manifest)
	}

	icons := map[string]string{"apple-touch-icon.png": "180x180"}
	var sizes []string
	for _, icon := range manifest.Icons {
		icons[icon.Src] = icon.Sizes
		sizes = append(sizes, icon.Sizes)
	}
	for _, want := range []string{"192x192", "512x512"} {
		if !slices.Contains(sizes, want) {
			t.Errorf("manifest has no %s icon", want)
		}
	}
	for src, sizes := range icons {
		rec := get(t, "/"+src)
		cfg, err := png.DecodeConfig(rec.Body)
		if rec.Code != http.StatusOK || err != nil {
			t.Errorf("%s: status %d, %v", src, rec.Code, err)
			continue
		}
		if got := fmt.Sprintf("%dx%d", cfg.Width, cfg.Height); got != sizes {
			t.Errorf("%s is %s, want %s", src, got, sizes)
		}
	}
}

func TestSpecIsServed(t *testing.T) {
	rec := get(t, "/api/openapi.yaml")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), "openapi: 3") {
		t.Fatalf("status %d, body %.60q", rec.Code, rec.Body.String())
	}
}

func TestListRooms(t *testing.T) {
	rec := get(t, "/api/rooms")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
	var got api.RoomList
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Rooms) != 2 || got.Rooms[0].Id != "office" || got.MaxTarget != 25 {
		t.Fatalf("got %+v", got)
	}
	if !got.Connected {
		t.Error("connected = false")
	}
	if got.Rooms[0].AiringState != api.AiringStateActive || got.Rooms[0].AiringUntil == nil || got.Rooms[0].TargetState != api.Held {
		t.Errorf("office = %+v", got.Rooms[0])
	}
	if got.Rooms[0].Mode != api.Off {
		t.Errorf("mode = %q, want off", got.Rooms[0].Mode)
	}
	if got.Rooms[1].Mode != api.Unknown {
		t.Errorf("a room that hasn't reported has mode %q, want unknown", got.Rooms[1].Mode)
	}
	if got.Away == nil || got.Away.Target != 17 || !got.Away.Until.Equal(time.Unix(90000, 0)) {
		t.Errorf("away = %+v", got.Away)
	}
	if got.Rooms[0].AwayState != api.AwayStateAway || *got.Rooms[0].AwayRestoreTarget != 21 {
		t.Errorf("office away = %s, %v", got.Rooms[0].AwayState, got.Rooms[0].AwayRestoreTarget)
	}
	if got.Rooms[1].AwayState != api.AwayStateNone || got.Rooms[1].AwayRestoreTarget != nil {
		t.Errorf("bedroom away = %s", got.Rooms[1].AwayState)
	}
	// Required by the contract: unknown values are null, not left out.
	if !strings.Contains(rec.Body.String(), `"target":null`) {
		t.Errorf("body %s has no null target", rec.Body.String())
	}
}

func TestSetTarget(t *testing.T) {
	f := &fakeRooms{}
	rec := post(t, handler(f), "/api/rooms/office/target", `{"target":20.5}`, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if f.id != "office" || f.target != 20.5 {
		t.Fatalf("got %s %v", f.id, f.target)
	}
}

func TestSetTargetErrors(t *testing.T) {
	tests := []struct {
		name string
		body string
		err  error
		want int
	}{
		{"bad json", `nope`, nil, http.StatusBadRequest},
		{"too large", `{"target":20,"x":"` + strings.Repeat("a", maxBodyBytes) + `"}`, nil, http.StatusBadRequest},
		{"unknown room", `{"target":20}`, controller.ErrUnknownRoom, http.StatusNotFound},
		{"out of range", `{"target":99}`, controller.ErrTargetOutOfRange, http.StatusBadRequest},
		{"unexpected", `{"target":20}`, errors.New("bug"), http.StatusInternalServerError},
		{"not saved", `{"target":20}`, controller.ErrNotSaved, http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := post(t, handler(&fakeRooms{err: tt.err}), "/api/rooms/office/target", tt.body, nil)
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d", rec.Code, tt.want)
			}
			var got api.Error
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Message == "" {
				t.Fatalf("body %q isn't an Error: %v", rec.Body.String(), err)
			}
		})
	}
}

func TestListRoomsShowsABrokerOutage(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/rooms", nil)
	req.Host = testHost
	rec := httptest.NewRecorder()
	Handler(&fakeRooms{}, fakeBroker{err: errors.New("down")}, nil).ServeHTTP(rec, req)
	var got api.RoomList
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || got.Connected {
		t.Fatalf("status %d, connected %v", rec.Code, got.Connected)
	}
}

func TestStartAiring(t *testing.T) {
	f := &fakeRooms{}
	rec := post(t, handler(f), "/api/rooms/office/airing", `{"minutes":30}`, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if f.id != "office" || f.airing != 30*time.Minute {
		t.Fatalf("got %s %v", f.id, f.airing)
	}
}

func TestStartAiringForFiveMinutes(t *testing.T) {
	f := &fakeRooms{}
	rec := post(t, handler(f), "/api/rooms/office/airing", `{"minutes":5}`, nil)
	if rec.Code != http.StatusAccepted || f.airing != 5*time.Minute {
		t.Fatalf("status %d, airing %v", rec.Code, f.airing)
	}
}

func TestStartAiringErrors(t *testing.T) {
	tests := []struct {
		name string
		body string
		err  error
		want int
	}{
		{"not allowed", `{"minutes":45}`, nil, http.StatusBadRequest},
		{"negative", `{"minutes":-15}`, nil, http.StatusBadRequest},
		{"missing", `{}`, nil, http.StatusBadRequest},
		{"bad json", `nope`, nil, http.StatusBadRequest},
		{"unknown room", `{"minutes":15}`, controller.ErrUnknownRoom, http.StatusNotFound},
		{"not saved", `{"minutes":15}`, controller.ErrNotSaved, http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeRooms{err: tt.err}
			rec := post(t, handler(f), "/api/rooms/office/airing", tt.body, nil)
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d", rec.Code, tt.want)
			}
			if tt.want == http.StatusBadRequest && f.airing != 0 {
				t.Fatal("airing started")
			}
		})
	}
}

func TestStopAiring(t *testing.T) {
	do := func(h http.Handler) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodDelete, "/api/rooms/office/airing", nil)
		req.Host = testHost
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	f := &fakeRooms{}
	if rec := do(handler(f)); rec.Code != http.StatusAccepted || f.stops != 1 {
		t.Fatalf("status %d, stops %d", rec.Code, f.stops)
	}
	if rec := do(handler(&fakeRooms{err: controller.ErrUnknownRoom})); rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
	if rec := do(handler(&fakeRooms{err: controller.ErrNotSaved})); rec.Code != http.StatusInternalServerError ||
		!strings.Contains(rec.Body.String(), notSaved) {
		t.Fatalf("status %d, body %s, want 500 saying it wasn't saved", rec.Code, rec.Body.String())
	}
}

func TestOtherWebsitesAreRefused(t *testing.T) {
	f := &fakeRooms{}
	rec := post(t, handler(f), "/api/rooms/office/target", `{"target":20}`, map[string]string{"Origin": "https://evil.example"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	var got api.Error
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Message == "" {
		t.Fatalf("body %q isn't an Error: %v", rec.Body.String(), err)
	}
	if f.id != "" {
		t.Fatal("the target was changed")
	}
	rec = post(t, handler(f), "/api/rooms/office/target", `{"target":20}`, map[string]string{"Origin": "http://" + testHost})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("same origin: status = %d, want 202", rec.Code)
	}
}

// With DNS rebinding the attacker's name points here, so Origin matches Host.
func TestDNSRebindingIsRefused(t *testing.T) {
	tests := []struct {
		host string
		want int
	}{
		{"evil.example", http.StatusForbidden},
		{"evil.example:30081", http.StatusForbidden},
		{"heating.example:30081", http.StatusAccepted},
		{"HEATING.example", http.StatusAccepted},
		{"localhost:8080", http.StatusAccepted},
		{"192.168.178.60:30081", http.StatusAccepted},
		{"[fd2a::1]:30081", http.StatusAccepted},
	}
	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			f := &fakeRooms{}
			req := httptest.NewRequest(http.MethodPost, "/api/rooms/office/target", strings.NewReader(`{"target":20}`))
			req.Host = tt.host
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", "http://"+tt.host)
			rec := httptest.NewRecorder()
			handler(f).ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d", rec.Code, tt.want)
			}
			if tt.want == http.StatusForbidden && f.id != "" {
				t.Fatal("the target was changed")
			}
		})
	}
}

func put(t *testing.T, h http.Handler, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
	req.Host = testHost
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestStartAway(t *testing.T) {
	f := &fakeRooms{}
	rec := put(t, handler(f), "/api/away", `{"until":"2026-12-04T18:00:00+01:00","target":17}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if !f.awayUntil.Equal(time.Date(2026, 12, 4, 17, 0, 0, 0, time.UTC)) || f.target != 17 {
		t.Fatalf("got %v %v", f.awayUntil, f.target)
	}
}

func TestStartAwayErrors(t *testing.T) {
	body := `{"until":"2026-12-04T18:00:00Z","target":17}`
	tests := []struct {
		name string
		body string
		err  error
		want int
	}{
		{"bad json", `nope`, nil, http.StatusBadRequest},
		{"bad time", `{"until":"Thursday","target":17}`, nil, http.StatusBadRequest},
		{"until", body, controller.ErrAwayUntil, http.StatusBadRequest},
		{"out of range", body, controller.ErrTargetOutOfRange, http.StatusBadRequest},
		{"no known target", body, controller.ErrNoKnownTarget, http.StatusConflict},
		{"not saved", body, controller.ErrNotSaved, http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := put(t, handler(&fakeRooms{err: tt.err}), "/api/away", tt.body)
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d", rec.Code, tt.want)
			}
			var got api.Error
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Message == "" {
				t.Fatalf("body %q isn't an Error: %v", rec.Body.String(), err)
			}
		})
	}
}

func TestEndAway(t *testing.T) {
	do := func(h http.Handler) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodDelete, "/api/away", nil)
		req.Host = testHost
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	f := &fakeRooms{}
	if rec := do(handler(f)); rec.Code != http.StatusAccepted || f.awayEnds != 1 {
		t.Fatalf("status %d, ends %d", rec.Code, f.awayEnds)
	}
	if rec := do(handler(&fakeRooms{err: controller.ErrNotSaved})); rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", rec.Code)
	}
}

func TestAwayFromAnotherWebsiteIsRefused(t *testing.T) {
	f := &fakeRooms{}
	req := httptest.NewRequest(http.MethodPut, "/api/away", strings.NewReader(`{"until":"2026-12-04T18:00:00Z","target":10}`))
	req.Host = testHost
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	handler(f).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !f.awayUntil.IsZero() {
		t.Fatalf("status %d, away started %v", rec.Code, f.awayUntil)
	}
}
