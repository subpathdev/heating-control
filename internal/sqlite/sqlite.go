// Package sqlite keeps the controller's saved airing and away in a SQLite
// database.
package sqlite

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	// Registers the pure Go "sqlite" driver.
	_ "modernc.org/sqlite"

	"github.com/subpathdev/heating-control/internal/controller"
)

// FileName is the database's name in the data directory.
const FileName = "heating-control.db"

//go:embed migrations/*.sql
var migrations embed.FS

// DB is the saved state. It is safe for concurrent use.
type DB interface {
	controller.Store
	// Backup writes a consistent copy of the database to path, which must not
	// exist yet. It works while the service runs.
	Backup(ctx context.Context, path string) error
	Close() error
}

type db struct {
	sql *sql.DB
}

// Open opens or creates the database in dir and brings its schema up to date.
func Open(ctx context.Context, dir string) (DB, error) {
	path := filepath.Join(dir, FileName)
	// WAL lets a backup read while the service writes. synchronous FULL makes a
	// commit durable before it returns. Temporary data stays in memory, because
	// the root filesystem is read-only.
	q := url.Values{}
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(FULL)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(ON)")
	q.Add("_pragma", "temp_store(MEMORY)")
	q.Set("_txlock", "immediate")
	conn, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?"+q.Encode())
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	// One writer, and pragmas apply per connection.
	conn.SetMaxOpenConns(1)
	d := &db{sql: conn}
	if err := d.migrate(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("migrate %s: %w", path, err), conn.Close())
	}
	return d, nil
}

func (d *db) Close() error {
	return d.sql.Close()
}

// migrate applies the migrations newer than the database's user_version, each in
// its own transaction. File n (counting from 1) brings the schema to version n.
func (d *db) migrate(ctx context.Context) error {
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	slices.Sort(files)
	var current int
	if err := d.sql.QueryRowContext(ctx, "PRAGMA user_version").Scan(&current); err != nil {
		return err
	}
	if current > len(files) {
		return fmt.Errorf("schema version %d is newer than this program (%d)", current, len(files))
	}
	for i, file := range files {
		version := i + 1
		name := filepath.Base(file)
		if prefix, _, _ := strings.Cut(name, "_"); prefix != fmt.Sprintf("%04d", version) {
			return fmt.Errorf("migration %s should be numbered %04d", name, version)
		}
		if version <= current {
			continue
		}
		body, err := migrations.ReadFile(file)
		if err != nil {
			return err
		}
		if err := d.apply(ctx, version, string(body)); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

func (d *db) apply(ctx context.Context, version int, body string) (err error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, tx.Rollback())
		}
	}()
	if _, err := tx.ExecContext(ctx, body); err != nil {
		return err
	}
	// PRAGMA takes no parameters, and version is an int.
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = "+strconv.Itoa(version)); err != nil {
		return err
	}
	return tx.Commit()
}

// airingRow is a row of the airing table.
type airingRow struct {
	roomID      string
	until       sql.NullString
	restoreMode string
	heldTarget  sql.NullFloat64
}

func toAiringRow(a controller.Airing) airingRow {
	row := airingRow{roomID: a.RoomID(), restoreMode: string(a.RestoreMode())}
	if until, ok := a.Until(); ok {
		row.until = sql.NullString{String: until.UTC().Format(time.RFC3339Nano), Valid: true}
	}
	if target, ok := a.HeldTarget(); ok {
		row.heldTarget = sql.NullFloat64{Float64: target, Valid: true}
	}
	return row
}

func (row airingRow) toAiring() (controller.Airing, error) {
	var until time.Time
	if row.until.Valid {
		var err error
		if until, err = time.Parse(time.RFC3339Nano, row.until.String); err != nil {
			return nil, fmt.Errorf("room %q: until: %w", row.roomID, err)
		}
	}
	mode, err := controller.ParseMode(row.restoreMode)
	if err != nil {
		return nil, fmt.Errorf("room %q: %w", row.roomID, err)
	}
	var target *float64
	if row.heldTarget.Valid {
		target = &row.heldTarget.Float64
	}
	return controller.RestoreAiring(row.roomID, until, mode, target)
}

func (d *db) Airings(ctx context.Context) ([]controller.Airing, error) {
	rows, err := d.sql.QueryContext(ctx, "SELECT room_id, until, restore_mode, held_target FROM airing ORDER BY room_id")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []controller.Airing
	for rows.Next() {
		var row airingRow
		if err := rows.Scan(&row.roomID, &row.until, &row.restoreMode, &row.heldTarget); err != nil {
			return nil, err
		}
		a, err := row.toAiring()
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (d *db) SaveAiring(ctx context.Context, a controller.Airing) error {
	row := toAiringRow(a)
	_, err := d.sql.ExecContext(ctx, `
		INSERT INTO airing (room_id, until, restore_mode, held_target) VALUES (?, ?, ?, ?)
		ON CONFLICT (room_id) DO UPDATE SET
			until = excluded.until, restore_mode = excluded.restore_mode, held_target = excluded.held_target`,
		row.roomID, row.until, row.restoreMode, row.heldTarget)
	return err
}

func (d *db) DeleteAiring(ctx context.Context, roomID string) error {
	_, err := d.sql.ExecContext(ctx, "DELETE FROM airing WHERE room_id = ?", roomID)
	return err
}

func (d *db) Backup(ctx context.Context, path string) error {
	_, err := d.sql.ExecContext(ctx, "VACUUM INTO ?", path)
	return err
}

// awayRow is a row of the away table.
type awayRow struct {
	roomID        string
	until         sql.NullString
	target        float64
	restoreTarget float64
}

func toAwayRow(a controller.Away) awayRow {
	row := awayRow{roomID: a.RoomID(), target: a.Target(), restoreTarget: a.RestoreTarget()}
	if until, ok := a.Until(); ok {
		row.until = sql.NullString{String: until.UTC().Format(time.RFC3339Nano), Valid: true}
	}
	return row
}

func (row awayRow) toAway() (controller.Away, error) {
	var until time.Time
	if row.until.Valid {
		var err error
		if until, err = time.Parse(time.RFC3339Nano, row.until.String); err != nil {
			return nil, fmt.Errorf("room %q: until: %w", row.roomID, err)
		}
	}
	return controller.RestoreAway(row.roomID, until, row.target, row.restoreTarget)
}

func (d *db) Aways(ctx context.Context) ([]controller.Away, error) {
	rows, err := d.sql.QueryContext(ctx, "SELECT room_id, until, target, restore_target FROM away ORDER BY room_id")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []controller.Away
	for rows.Next() {
		var row awayRow
		if err := rows.Scan(&row.roomID, &row.until, &row.target, &row.restoreTarget); err != nil {
			return nil, err
		}
		a, err := row.toAway()
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (d *db) SaveAway(ctx context.Context, a controller.Away) error {
	row := toAwayRow(a)
	_, err := d.sql.ExecContext(ctx, `
		INSERT INTO away (room_id, until, target, restore_target) VALUES (?, ?, ?, ?)
		ON CONFLICT (room_id) DO UPDATE SET
			until = excluded.until, target = excluded.target, restore_target = excluded.restore_target`,
		row.roomID, row.until, row.target, row.restoreTarget)
	return err
}

func (d *db) DeleteAway(ctx context.Context, roomID string) error {
	_, err := d.sql.ExecContext(ctx, "DELETE FROM away WHERE room_id = ?", roomID)
	return err
}
