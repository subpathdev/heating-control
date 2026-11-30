-- One row per room that is airing, or whose airing has ended and is waiting for
-- the thermostat to heat again.
CREATE TABLE airing (
    room_id      TEXT PRIMARY KEY,
    -- RFC 3339 in UTC. NULL once airing has ended.
    until        TEXT,
    restore_mode TEXT NOT NULL CHECK (restore_mode IN ('heat', 'auto')),
    -- A target chosen during airing, in °C. NULL if there is none.
    held_target  REAL
) STRICT;
