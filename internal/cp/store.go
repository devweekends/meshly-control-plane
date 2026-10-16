package cp

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

// Database: the single source of truth behind every module. SQLite for the MVP;
// the SQL is plain enough to move to PostgreSQL.
const schema = `
CREATE TABLE IF NOT EXISTS keys(
  key TEXT PRIMARY KEY, uses_left INTEGER NOT NULL, expires_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS machines(
  id TEXT PRIMARY KEY, name TEXT NOT NULL, token_hash TEXT NOT NULL,
  cpu_milli INTEGER NOT NULL, mem_mb INTEGER NOT NULL,
  host_free_cpu INTEGER NOT NULL DEFAULT 0, host_free_mem INTEGER NOT NULL DEFAULT 0,
  host_busy_pct REAL NOT NULL DEFAULT 0, host_mem_total INTEGER NOT NULL DEFAULT 0, host_mem_avail INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL, last_seen INTEGER NOT NULL, version INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS units(
  id TEXT PRIMARY KEY, machine_id TEXT NOT NULL, cpu_milli INTEGER NOT NULL, mem_mb INTEGER NOT NULL,
  owner TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS workloads(
  id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, kind TEXT NOT NULL, image TEXT NOT NULL,
  port INTEGER NOT NULL, cmd TEXT NOT NULL, cpu_milli INTEGER NOT NULL, mem_mb INTEGER NOT NULL,
  replicas INTEGER NOT NULL, retries INTEGER NOT NULL, owner TEXT NOT NULL, state TEXT NOT NULL,
  created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS instances(
  id TEXT PRIMARY KEY, workload_id TEXT NOT NULL, machine_id TEXT NOT NULL, unit_id TEXT NOT NULL DEFAULT '',
  attempt INTEGER NOT NULL, state TEXT NOT NULL, exit_code INTEGER,
  output TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS instances_machine ON instances(machine_id, state);
CREATE INDEX IF NOT EXISTS instances_workload ON instances(workload_id, state);
CREATE INDEX IF NOT EXISTS instances_unit ON instances(unit_id, state);
CREATE TABLE IF NOT EXISTS heartbeats(
  machine_id TEXT NOT NULL, at INTEGER NOT NULL, cpu_busy_pct REAL NOT NULL, mem_avail_mb INTEGER NOT NULL);
`

// active instance states hold capacity and are part of a machine's desired state.
const active = `('assigned','starting','running')`

// openStore opens SQLite with one connection, so every write is serialized: a
// placement's capacity check and its reservation can never interleave with another.
func openStore(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	return db, nil
}

func newID(prefix string) string {
	b := make([]byte, 4)
	rand.Read(b)
	return prefix + "-" + hex.EncodeToString(b)
}

func newSecret() string {
	b := make([]byte, 24)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func hashToken(t string) string {
	s := sha256.Sum256([]byte(t))
	return hex.EncodeToString(s[:])
}

func nowMS() int64 { return time.Now().UnixMilli() }

func encodeCmd(c []string) string {
	b, _ := json.Marshal(c)
	return string(b)
}

func decodeCmd(s string) []string {
	var c []string
	json.Unmarshal([]byte(s), &c)
	return c
}
