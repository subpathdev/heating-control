-- One row per room that is part of away, until its thermostat confirms the
-- target from before.
CREATE TABLE away (
    room_id        TEXT PRIMARY KEY,
    -- RFC 3339 in UTC. NULL once away has ended.
    until          TEXT,
    -- The away target, in °C.
    target         REAL NOT NULL,
    -- The target from before away, in °C.
    restore_target REAL NOT NULL
) STRICT;
