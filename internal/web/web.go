// Package web serves the phone page and implements the API in internal/api.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/subpathdev/heating-control/internal/api"
	"github.com/subpathdev/heating-control/internal/controller"
	"github.com/subpathdev/heating-control/internal/health"
)

//go:generate go run icon.go

//go:embed static
var static embed.FS

// The image is FROM scratch, so there's no /etc/mime.types to look this up in.
func init() {
	if err := mime.AddExtensionType(".webmanifest", "application/manifest+json"); err != nil {
		panic(err)
	}
}

const maxBodyBytes = 1024

// notSaved is shown on the page after "Not changed: ".
const notSaved = "the server couldn't save it"

// Rooms is what the page can read and change.
type Rooms interface {
	Rooms() []controller.RoomStatus
	Limits() (min, max float64)
	SetTarget(id string, target float64) error
	StartAiring(id string, d time.Duration) error
	StopAiring(id string) error
	StartAway(until time.Time, target float64) error
	EndAway() error
}

// Handler returns the page, the API and its OpenAPI document. The page has no
// login, so it refuses requests from other websites, and allowedHosts protects
// that check against DNS rebinding.
func Handler(rooms Rooms, broker health.Checker, allowedHosts []string) http.Handler {
	mux := http.NewServeMux()
	content, err := fs.Sub(static, "static")
	if err != nil {
		panic(err)
	}
	mux.Handle("GET /", http.FileServerFS(content))

	mux.HandleFunc("GET /api/openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		if _, err := w.Write(api.Spec); err != nil {
			log.Printf("write openapi.yaml: %v", err)
		}
	})

	strict := api.NewStrictHandlerWithOptions(server{rooms: rooms, broker: broker}, nil, api.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: badRequest,
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			log.Printf("api: %v", err)
			writeError(w, http.StatusInternalServerError, "internal error")
		},
	})
	api.HandlerWithOptions(strict, api.StdHTTPServerOptions{
		BaseRouter:       mux,
		ErrorHandlerFunc: badRequest,
		Middlewares:      []api.MiddlewareFunc{limitBody},
	})

	crossOrigin := http.NewCrossOriginProtection()
	crossOrigin.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusForbidden, "request from another website")
	}))
	return checkHost(allowedHosts, noFraming(crossOrigin.Handler(mux)))
}

// noFraming forbids other pages to embed this one. Requests from a framed page
// are same-origin, so without this another website could frame the page and
// trick a tap on its buttons.
func noFraming(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		w.Header().Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

// checkHost refuses unknown host names. With DNS rebinding another website's
// name points at this server, so its requests look same-origin. Such a request
// always carries that name, never an IP address.
func checkHost(allowedHosts []string, next http.Handler) http.Handler {
	allowed := map[string]bool{"localhost": true}
	for _, h := range allowedHosts {
		allowed[strings.ToLower(h)] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		host = strings.Trim(host, "[]")
		if net.ParseIP(host) == nil && !allowed[strings.ToLower(host)] {
			writeError(w, http.StatusForbidden, "unknown host name, add it to allowedHosts")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// server implements api.StrictServerInterface.
type server struct {
	rooms  Rooms
	broker health.Checker
}

func (s server) ListRooms(ctx context.Context, _ api.ListRoomsRequestObject) (api.ListRoomsResponseObject, error) {
	statuses := s.rooms.Rooms()
	rooms := make([]api.Room, 0, len(statuses))
	var away *api.Away
	for _, r := range statuses {
		if away == nil && r.AwayUntil != nil && r.AwayTarget != nil {
			away = &api.Away{Until: *r.AwayUntil, Target: *r.AwayTarget}
		}
		rooms = append(rooms, api.Room{
			Id:                r.ID,
			Label:             r.Label,
			Temperature:       r.Temperature,
			Target:            r.Target,
			TargetState:       api.TargetState(r.TargetState),
			Mode:              toAPIMode(r.Mode),
			Heating:           r.Heating,
			AiringState:       api.AiringState(r.AiringState),
			AiringUntil:       r.AiringUntil,
			AwayState:         toAPIAwayState(r),
			AwayRestoreTarget: r.AwayRestoreTarget,
			LastSeen:          r.LastSeen,
			CommandFailed:     r.CommandFailed,
		})
	}
	min, max := s.rooms.Limits()
	noStore := "no-store"
	return api.ListRooms200JSONResponse{
		Body: api.RoomList{
			Rooms:     rooms,
			Away:      away,
			Connected: s.broker.Check(ctx) == nil,
			MinTarget: min,
			MaxTarget: max,
		},
		Headers: api.ListRooms200ResponseHeaders{CacheControl: &noStore},
	}, nil
}

func (s server) SetRoomTarget(_ context.Context, r api.SetRoomTargetRequestObject) (api.SetRoomTargetResponseObject, error) {
	switch err := s.rooms.SetTarget(r.Id, r.Body.Target); {
	case err == nil:
		return api.SetRoomTarget202Response{}, nil
	case errors.Is(err, controller.ErrUnknownRoom):
		return api.SetRoomTarget404JSONResponse{Message: err.Error()}, nil
	case errors.Is(err, controller.ErrTargetOutOfRange):
		return api.SetRoomTarget400JSONResponse{Message: err.Error()}, nil
	case errors.Is(err, controller.ErrNotSaved):
		return api.SetRoomTarget500JSONResponse{Message: notSaved}, nil
	default:
		return nil, err
	}
}

func (s server) StartRoomAiring(_ context.Context, r api.StartRoomAiringRequestObject) (api.StartRoomAiringResponseObject, error) {
	if !r.Body.Minutes.Valid() {
		return api.StartRoomAiring400JSONResponse{Message: "minutes must be 5, 15, 30 or 60"}, nil
	}
	switch err := s.rooms.StartAiring(r.Id, time.Duration(r.Body.Minutes)*time.Minute); {
	case err == nil:
		return api.StartRoomAiring202Response{}, nil
	case errors.Is(err, controller.ErrUnknownRoom):
		return api.StartRoomAiring404JSONResponse{Message: err.Error()}, nil
	case errors.Is(err, controller.ErrNotSaved):
		return api.StartRoomAiring500JSONResponse{Message: notSaved}, nil
	default:
		return nil, err
	}
}

func (s server) StopRoomAiring(_ context.Context, r api.StopRoomAiringRequestObject) (api.StopRoomAiringResponseObject, error) {
	switch err := s.rooms.StopAiring(r.Id); {
	case err == nil:
		return api.StopRoomAiring202Response{}, nil
	case errors.Is(err, controller.ErrUnknownRoom):
		return api.StopRoomAiring404JSONResponse{Message: err.Error()}, nil
	case errors.Is(err, controller.ErrNotSaved):
		return api.StopRoomAiring500JSONResponse{Message: notSaved}, nil
	default:
		return nil, err
	}
}

func (s server) StartAway(_ context.Context, r api.StartAwayRequestObject) (api.StartAwayResponseObject, error) {
	switch err := s.rooms.StartAway(r.Body.Until, r.Body.Target); {
	case err == nil:
		return api.StartAway202Response{}, nil
	case errors.Is(err, controller.ErrAwayUntil), errors.Is(err, controller.ErrTargetOutOfRange):
		return api.StartAway400JSONResponse{Message: err.Error()}, nil
	case errors.Is(err, controller.ErrNoKnownTarget):
		return api.StartAway409JSONResponse{Message: err.Error()}, nil
	case errors.Is(err, controller.ErrNotSaved):
		return api.StartAway500JSONResponse{Message: notSaved}, nil
	default:
		return nil, err
	}
}

func (s server) EndAway(context.Context, api.EndAwayRequestObject) (api.EndAwayResponseObject, error) {
	switch err := s.rooms.EndAway(); {
	case err == nil:
		return api.EndAway202Response{}, nil
	case errors.Is(err, controller.ErrNotSaved):
		return api.EndAway500JSONResponse{Message: notSaved}, nil
	default:
		return nil, err
	}
}

func toAPIAwayState(r controller.RoomStatus) api.AwayState {
	switch {
	case r.AwayRestoreTarget == nil:
		return api.AwayStateNone
	case r.AwayUntil != nil:
		return api.AwayStateAway
	default:
		return api.AwayStateRestoring
	}
}

func toAPIMode(m controller.Mode) api.Mode {
	switch m {
	case controller.ModeOff:
		return api.Off
	case controller.ModeAuto:
		return api.Auto
	case controller.ModeHeat:
		return api.Heat
	default:
		return api.Unknown
	}
}

func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		next.ServeHTTP(w, r)
	})
}

func badRequest(w http.ResponseWriter, _ *http.Request, err error) {
	writeError(w, http.StatusBadRequest, err.Error())
}

func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(api.Error{Message: message}); err != nil {
		log.Printf("write error: %v", err)
	}
}
