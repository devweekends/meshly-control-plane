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
// the SQL is plain enough to move to PostgreSQL. Metrics live in their own file
// (metrics.go), so a stream of readings never slows down scheduling.
const schema = `
CREATE TABLE IF NOT EXISTS keys(
  key TEXT PRIMARY KEY, uses_left INTEGER NOT NULL, expires_at INTEGER NOT NULL,
  owner_id TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS machines(
  id TEXT PRIMARY KEY, name TEXT NOT NULL, token_hash TEXT NOT NULL,
  cpu_milli INTEGER NOT NULL, mem_mb INTEGER NOT NULL,
  host_free_cpu INTEGER NOT NULL DEFAULT 0, host_free_mem INTEGER NOT NULL DEFAULT 0,
  host_busy_pct REAL NOT NULL DEFAULT 0, host_mem_total INTEGER NOT NULL DEFAULT 0, host_mem_avail INTEGER NOT NULL DEFAULT 0,
  dev_busy_pct REAL NOT NULL DEFAULT 0, dev_mem_total INTEGER NOT NULL DEFAULT 0, dev_mem_avail INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL, runtime_error TEXT NOT NULL DEFAULT '',
  last_seen INTEGER NOT NULL, version INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL,
  owner_id TEXT NOT NULL DEFAULT '', online_since INTEGER NOT NULL DEFAULT 0, pool_ms INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS workloads(
  id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, kind TEXT NOT NULL, image TEXT NOT NULL,
  port INTEGER NOT NULL, cmd TEXT NOT NULL, cpu_milli INTEGER NOT NULL, mem_mb INTEGER NOT NULL,
  replicas INTEGER NOT NULL, retries INTEGER NOT NULL, owner TEXT NOT NULL, state TEXT NOT NULL,
  created_at INTEGER NOT NULL, created_by TEXT NOT NULL DEFAULT '', size TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS instances(
  id TEXT PRIMARY KEY, workload_id TEXT NOT NULL, machine_id TEXT NOT NULL,
  attempt INTEGER NOT NULL, state TEXT NOT NULL, exit_code INTEGER,
  output TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL,
  started_at INTEGER NOT NULL DEFAULT 0, ended_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS instances_machine ON instances(machine_id, state);
CREATE INDEX IF NOT EXISTS instances_workload ON instances(workload_id, state);
CREATE TABLE IF NOT EXISTS users(
  id TEXT PRIMARY KEY, email TEXT NOT NULL UNIQUE, name TEXT NOT NULL, pass_hash TEXT NOT NULL,
  created_at INTEGER NOT NULL, is_admin INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS sessions(
  token_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL, expires_at INTEGER NOT NULL);
`

// addedColumns brings databases made by older builds up to the schema above:
// ALTER TABLE adds what is missing, so existing machines and workloads keep working.
var addedColumns = []struct{ table, column, decl string }{
	{"keys", "owner_id", "TEXT NOT NULL DEFAULT ''"},
	{"machines", "dev_busy_pct", "REAL NOT NULL DEFAULT 0"},
	{"machines", "dev_mem_total", "INTEGER NOT NULL DEFAULT 0"},
	{"machines", "dev_mem_avail", "INTEGER NOT NULL DEFAULT 0"},
	{"machines", "runtime_error", "TEXT NOT NULL DEFAULT ''"},
	{"machines", "owner_id", "TEXT NOT NULL DEFAULT ''"},
	{"machines", "online_since", "INTEGER NOT NULL DEFAULT 0"},
	{"machines", "pool_ms", "INTEGER NOT NULL DEFAULT 0"},
	{"workloads", "created_by", "TEXT NOT NULL DEFAULT ''"},
	{"workloads", "size", "TEXT NOT NULL DEFAULT ''"},
	{"instances", "started_at", "INTEGER NOT NULL DEFAULT 0"},
	{"instances", "ended_at", "INTEGER NOT NULL DEFAULT 0"},
	{"users", "is_admin", "INTEGER NOT NULL DEFAULT 0"},
}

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
	for _, c := range addedColumns {
		var n int
		db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, c.table, c.column).Scan(&n)
		if n == 0 {
			if _, err := db.Exec(`ALTER TABLE ` + c.table + ` ADD COLUMN ` + c.column + ` ` + c.decl); err != nil {
				return nil, fmt.Errorf("schema: add %s.%s: %w", c.table, c.column, err)
			}
		}
	}
	return db, nil
}

// endInstance closes an instance's usage record: from the moment it started
// running until now. Usage (and so credits) comes from these two times.
const endInstance = `ended_at = CASE WHEN started_at > 0 AND ended_at = 0 THEN ? ELSE ended_at END`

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
