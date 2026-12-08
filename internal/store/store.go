// Package store is the SQLite-backed state: request log, model health,
// leaderboard scores, admin sessions and async job routing.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

// Request is one logged proxy request. No prompt or response content is stored.
type Request struct {
	TS          int64 // unix ms
	Client      string
	Preset      string
	Requested   string
	Model       string
	Upstream    string
	Path        string
	Status      int
	OK          bool
	LatencyMS   int
	TTFTMS      int
	InTok       int
	OutTok      int
	CachedTok   int
	CatalogCost float64 // IDR at catalog prices
	Billing     string  // free | plan | payg
	Stream      bool
	Attempt     int
	RTKSaved    int
	Err         string
	Session     string // session id the request belonged to ("" when none)
	Key         string // hint of the xellter API key the caller used (never the key itself)
	// UpstreamModel is the model the upstream says it used, for a service call that names one (X search); "" otherwise.
	UpstreamModel string
	// Unit and Units say what a non-chat call produced, in the unit the catalog bills it in (image, second,
	// 1k_chars, song), so the Usage page can price the same work on another model. "service" is a call that is not
	// a model at all (X search). Chat rows leave both empty.
	Unit  string
	Units float64
}

// ModelStat is aggregated health of one model.
type ModelStat struct {
	N         int
	OK        int
	AvgLat    float64
	AvgTTFT   float64
	LastError string
}

// Store wraps the database.
type Store struct {
	db   *sql.DB
	logC chan Request
	// dropped counts rows thrown away because the queue was full, lost counts rows the database refused. Both are
	// shown on /healthz: a log that silently loses requests makes the usage page and the health rules lie.
	dropped, lost atomic.Uint64
	wg            sync.WaitGroup
	stop          chan struct{}
	// closeOnce makes Close safe to call twice: the shutdown path and a test's cleanup
	// can both reach it, and closing a closed channel is a panic.
	closeOnce sync.Once
}

const schema = `
CREATE TABLE IF NOT EXISTS requests(
 id INTEGER PRIMARY KEY, ts INTEGER NOT NULL, client TEXT, preset TEXT, requested TEXT, model TEXT, upstream TEXT, path TEXT,
 status INTEGER, ok INTEGER, latency_ms INTEGER, ttft_ms INTEGER, in_tok INTEGER, out_tok INTEGER, cached_tok INTEGER,
 cost REAL, billing TEXT, stream INTEGER, attempt INTEGER, rtk_saved INTEGER, err TEXT, session TEXT, api_key TEXT);
CREATE INDEX IF NOT EXISTS req_ts ON requests(ts);
CREATE INDEX IF NOT EXISTS req_model_ts ON requests(model, ts);
CREATE INDEX IF NOT EXISTS req_up_ts ON requests(upstream, ts);
CREATE INDEX IF NOT EXISTS req_client_ts ON requests(client, ts);
CREATE TABLE IF NOT EXISTS sessions(id TEXT PRIMARY KEY, exp INTEGER NOT NULL, ip TEXT, ua TEXT, created INTEGER, last_refresh INTEGER);
CREATE TABLE IF NOT EXISTS jobs(id TEXT PRIMARY KEY, upstream TEXT NOT NULL, ts INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS kv(k TEXT PRIMARY KEY, v TEXT);
CREATE TABLE IF NOT EXISTS config_history(id TEXT PRIMARY KEY, yaml TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS effort_facts(model TEXT, level TEXT, verdict TEXT, at INTEGER NOT NULL, PRIMARY KEY(model,level));
DROP TABLE IF EXISTS effort_thinkers;
CREATE TABLE IF NOT EXISTS model_events(id INTEGER PRIMARY KEY, ts INTEGER NOT NULL, client TEXT, preset TEXT, model TEXT, kind TEXT, reason TEXT, until_ts INTEGER, strikes INTEGER);
CREATE INDEX IF NOT EXISTS ev_cp ON model_events(client, preset, ts);
CREATE TABLE IF NOT EXISTS balance_log(ts INTEGER NOT NULL, account TEXT NOT NULL, idr REAL NOT NULL);
CREATE INDEX IF NOT EXISTS bal_acct_ts ON balance_log(account, ts);
CREATE TABLE IF NOT EXISTS bench(model TEXT NOT NULL, arena TEXT NOT NULL, value REAL, rating REAL, lo REAL, hi REAL, matched TEXT, date TEXT, votes REAL, PRIMARY KEY(model, arena));
`

// Open creates or opens the database in dir.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	dsn := "file:" + filepath.Join(dir, "xellter.db") + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if _, err := db.Exec(schema); err != nil {
		return nil, err
	}
	// The request log and the leaderboard scores are the only history xellter
	// keeps, and they live in this one file. Deleting it silently throws them
	// away and the service comes back as if it had never run, so a marker file
	// next to the database records that it existed: a database that reappears
	// without its marker means the file was lost, and the operator is told
	// (see checkLost).
	if err := checkLost(dir, db); err != nil {
		return nil, err
	}
	// databases created before the "shadow" -> "preset" rename
	var n int
	if db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('requests') WHERE name='shadow'`).Scan(&n) == nil && n > 0 {
		if _, err := db.Exec(`ALTER TABLE requests RENAME COLUMN shadow TO preset`); err != nil {
			return nil, err
		}
	}
	// the trial mechanism is gone: the canary flag and the first-seen dates are no longer used
	if db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('requests') WHERE name='canary'`).Scan(&n) == nil && n > 0 {
		if _, err := db.Exec(`ALTER TABLE requests DROP COLUMN canary`); err != nil {
			return nil, err
		}
	}
	if _, err := db.Exec(`DROP TABLE IF EXISTS seen`); err != nil {
		return nil, err
	}
	// judging is gone: quality comes from leaderboards and configured benchmarks only,
	// so the stored scores and the "_system" rows the judge wrote are dropped
	if _, err := db.Exec(`DROP TABLE IF EXISTS jev`); err != nil {
		return nil, err
	}
	if _, err := db.Exec(`DELETE FROM requests WHERE client='_system'`); err != nil {
		return nil, err
	}
	// the session and api_key columns arrived with the rewrite: the panel's per-session and per-key views need them
	for _, col := range []string{"session", "api_key", "upstream_model"} {
		if db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('requests') WHERE name=?`, col).Scan(&n) == nil && n == 0 {
			if _, err := db.Exec(`ALTER TABLE requests ADD COLUMN ` + col + ` TEXT`); err != nil {
				return nil, err
			}
		}
	}
	// the media unit columns arrived with the estimated saved cost: older rows have none and are not priced elsewhere
	for _, c := range [][2]string{{"unit", "TEXT"}, {"units", "REAL"}} {
		if db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('requests') WHERE name=?`, c[0]).Scan(&n) == nil && n == 0 {
			if _, err := db.Exec(`ALTER TABLE requests ADD COLUMN ` + c[0] + ` ` + c[1]); err != nil {
				return nil, err
			}
		}
	}
	// sliding sessions (ADR 0044): older databases have no last_refresh column
	if db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('sessions') WHERE name='last_refresh'`).Scan(&n) == nil && n == 0 {
		if _, err := db.Exec(`ALTER TABLE sessions ADD COLUMN last_refresh INTEGER`); err != nil {
			return nil, err
		}
	}
	// the session index needs the column above, so it is created after the migration, not in the schema
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS req_session ON requests(session, ts)`); err != nil {
		return nil, err
	}
	// the bench table became one row per (model, arena): a score from another source is a different fact, not a
	// replacement. The old shape held one arena per model, so it is rebuilt rather than migrated.
	if db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('bench') WHERE name='model'`).Scan(&n) == nil {
		var pk int
		_ = db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('bench') WHERE pk>0`).Scan(&pk)
		if pk < 2 {
			if _, err := db.Exec(`DROP TABLE IF EXISTS bench`); err != nil {
				return nil, err
			}
			if _, err := db.Exec(schema); err != nil {
				return nil, err
			}
		}
	}
	// One-time non-destructive migration of legacy IDR costs in SQLite to canonical USD.
	var migrated string
	_ = db.QueryRow(`SELECT v FROM kv WHERE k='currency_migrated_usd'`).Scan(&migrated)
	if migrated == "" {
		var reqN int
		_ = db.QueryRow(`SELECT COUNT(*) FROM requests`).Scan(&reqN)
		var balN int
		_ = db.QueryRow(`SELECT COUNT(*) FROM balance_log`).Scan(&balN)
		if reqN > 0 || balN > 0 {
			if tx, err := db.Begin(); err == nil {
				_, _ = tx.Exec(`UPDATE requests SET cost = cost / 17500.0 WHERE cost != 0`)
				_, _ = tx.Exec(`UPDATE balance_log SET idr = idr / 17500.0 WHERE idr != 0`)
				_, _ = tx.Exec(`INSERT OR REPLACE INTO kv(k,v) VALUES('currency_migrated_usd','1')`)
				_ = tx.Commit()
			}
		} else {
			_, _ = db.Exec(`INSERT OR REPLACE INTO kv(k,v) VALUES('currency_migrated_usd','1')`)
		}
	}
	s := &Store{db: db, logC: make(chan Request, 1024), stop: make(chan struct{})}
	s.wg.Add(1)
	go s.writer()
	return s, nil
}

// Close flushes the log queue and closes the database.
//
// It is safe to call more than once: the shutdown path and a test's cleanup can both
// reach it, and closing a closed channel is a panic that takes the process down.
func (s *Store) Close() error {
	s.closeOnce.Do(func() {
		close(s.stop)
		s.wg.Wait()
	})
	return s.db.Close()
}

// Log queues a request row; it never blocks the hot path (drops when full).
func (s *Store) Log(r Request) {
	select {
	case s.logC <- r:
	default:
		s.dropped.Add(1)
	}
}

// LogLoss reports how many request rows were dropped because the queue was full, and how many the database
// refused to write, since the process started.
func (s *Store) LogLoss() (dropped, lost uint64) { return s.dropped.Load(), s.lost.Load() }

func (s *Store) writer() {
	defer s.wg.Done()
	t := time.NewTicker(time.Second)
	defer t.Stop()
	var batch []Request
	flush := func() {
		if len(batch) == 0 {
			return
		}
		tx, err := s.db.Begin()
		if err != nil {
			s.lost.Add(uint64(len(batch)))
			batch = batch[:0]
			return
		}
		st, err := tx.Prepare(`INSERT INTO requests(ts,client,preset,requested,model,upstream,path,status,ok,latency_ms,ttft_ms,in_tok,out_tok,cached_tok,cost,billing,stream,attempt,rtk_saved,err,session,api_key,upstream_model,unit,units) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err == nil {
			for _, r := range batch {
				_, err = st.Exec(r.TS, r.Client, r.Preset, r.Requested, r.Model, r.Upstream, r.Path, r.Status, b2i(r.OK), r.LatencyMS, r.TTFTMS, r.InTok, r.OutTok, r.CachedTok, r.CatalogCost, r.Billing, b2i(r.Stream), r.Attempt, r.RTKSaved, r.Err, r.Session, r.Key, r.UpstreamModel, r.Unit, r.Units)
				if err != nil {
					s.lost.Add(1)
				}
			}
			st.Close()
		} else {
			s.lost.Add(uint64(len(batch)))
		}
		if err := tx.Commit(); err != nil {
			s.lost.Add(uint64(len(batch)))
		}
		batch = batch[:0]
	}
	for {
		select {
		case r := <-s.logC:
			batch = append(batch, r)
			if len(batch) >= 200 {
				flush()
			}
		case <-t.C:
			flush()
		case <-s.stop:
			for {
				select {
				case r := <-s.logC:
					batch = append(batch, r)
				default:
					flush()
					return
				}
			}
		}
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Flush waits until queued rows are written (used by tests and shutdown).
func (s *Store) Flush() {
	for i := 0; i < 50 && len(s.logC) > 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(1100 * time.Millisecond)
}

// Stats aggregates per-model health over the window.
func (s *Store) Stats(since time.Time) (map[string]ModelStat, error) {
	rows, err := s.db.Query(`SELECT model, COUNT(*), SUM(ok), AVG(CASE WHEN ok=1 THEN latency_ms END), AVG(CASE WHEN ok=1 AND ttft_ms>0 THEN ttft_ms END) FROM requests WHERE ts>=? AND model!='' GROUP BY model`, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ModelStat{}
	for rows.Next() {
		var m string
		var st ModelStat
		var ok sql.NullInt64
		var lat, ttft sql.NullFloat64
		if err := rows.Scan(&m, &st.N, &ok, &lat, &ttft); err != nil {
			return nil, err
		}
		st.OK = int(ok.Int64)
		st.AvgLat, st.AvgTTFT = lat.Float64, ttft.Float64
		out[m] = st
	}
	return out, rows.Err()
}

// FreeTimes returns request timestamps (ms) of an upstream since t for free-model traffic.
func (s *Store) FreeTimes(upstream string, since time.Time) ([]int64, error) {
	return s.times(`SELECT ts FROM requests WHERE upstream=? AND ts>=? AND billing='free' ORDER BY ts`, upstream, since)
}

// AllTimes returns all request timestamps (ms) of an upstream since t.
func (s *Store) AllTimes(upstream string, since time.Time) ([]int64, error) {
	return s.times(`SELECT ts FROM requests WHERE upstream=? AND ts>=? ORDER BY ts`, upstream, since)
}

func (s *Store) times(q, upstream string, since time.Time) ([]int64, error) {
	rows, err := s.db.Query(q, upstream, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var t int64
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// PlanSpend returns (ts, catalogCost) of plan-billed requests of an upstream since t.
func (s *Store) PlanSpend(upstream string, since time.Time) ([]TimedCost, error) {
	rows, err := s.db.Query(`SELECT ts, cost FROM requests WHERE upstream=? AND ts>=? AND billing='plan' ORDER BY ts`, upstream, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TimedCost
	for rows.Next() {
		var c TimedCost
		if err := rows.Scan(&c.TS, &c.Cost); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// TimedCost is a spend sample.
type TimedCost struct {
	TS   int64
	Cost float64
}

// ClientSpend sums catalog cost of a client since t.
func (s *Store) ClientSpend(client string, since time.Time) (float64, error) {
	var v sql.NullFloat64
	err := s.db.QueryRow(`SELECT SUM(cost) FROM requests WHERE client=? AND ts>=?`, client, since.UnixMilli()).Scan(&v)
	return v.Float64, err
}

// PresetSpend sums the cost of one client's preset since t, in rupiah (the log holds rupiah, ADR 0043).
func (s *Store) PresetSpend(client, preset string, since time.Time) (float64, error) {
	var v sql.NullFloat64
	err := s.db.QueryRow(`SELECT SUM(cost) FROM requests WHERE client=? AND preset=? AND ts>=?`, client, preset, since.UnixMilli()).Scan(&v)
	return v.Float64, err
}

// TokenMix sums the answered requests of one client that carried tokens since a time: the chat-shaped traffic,
// because an image or a transcription logs no tokens. It is what the model picker prices an average request with.
func (s *Store) TokenMix(client string, since time.Time) (requests int, in, cached, out int64, err error) {
	err = s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(in_tok),0), COALESCE(SUM(cached_tok),0), COALESCE(SUM(out_tok),0)
		FROM requests WHERE client=? AND ts>=? AND ok=1 AND (in_tok>0 OR out_tok>0)`, client, since.UnixMilli()).Scan(&requests, &in, &cached, &out)
	return
}

// UsageRow is one aggregate row: the dashboard's chart buckets and the usage drill-down (client, preset,
// model, key) all use this shape. Only the fields of the requested grouping are filled.
type UsageRow struct {
	Key      string  `json:"key,omitempty"` // the bucket or dimension value
	Client   string  `json:"client,omitempty"`
	Preset   string  `json:"preset,omitempty"`
	Model    string  `json:"model,omitempty"`
	APIKey   string  `json:"api_key,omitempty"`
	Billing  string  `json:"billing,omitempty"`
	Requests int     `json:"requests"`
	Errors   int     `json:"errors"`
	InTok    int64   `json:"in_tok"`
	OutTok   int64   `json:"out_tok"`
	Cached   int64   `json:"cached_tok"`
	Cost     float64 `json:"cost_usd"`
	AvgLat   float64 `json:"avg_latency_ms"`
	P99Lat   int     `json:"p99_latency_ms"` // 99th percentile of the answered calls' total time; 0 = none answered
	RTKSaved int64   `json:"rtk_saved"`
}

// usageCols maps a Usage group name to the SQL expression it groups by.
var usageCols = map[string]string{
	"client": "client", "model": "model", "upstream": "upstream", "preset": "preset", "key": "api_key",
	"preset_model": "preset||'|'||model",
	"hour":         "strftime('%Y-%m-%d %H:00', ts/1000, 'unixepoch')",
	"minute":       "strftime('%Y-%m-%d %H:%M', ts/1000, 'unixepoch')",
	"day":          "strftime('%Y-%m-%d', ts/1000, 'unixepoch')",
}

// UnitSpend is what one group spent on one kind of non-chat work.
type UnitSpend struct {
	Unit  string  `json:"unit"`
	Units float64 `json:"units"`
	Cost  float64 `json:"cost_usd"`
	// The tokens and RTK characters of these calls, which matter for "systemone": it is chat-shaped, but it is a
	// service with its own price, so its tokens must leave the text side of a comparison.
	InTok, OutTok, CachedTok, RTKSaved int64
}

// MediaSpend sums the non-chat work of each group (the same groups and keys as Usage): units and rupiah per
// unit. Only answered requests count, so a call that gave up is not priced as work done.
func (s *Store) MediaSpend(group string, since time.Time, client, preset string) (map[string][]UnitSpend, error) {
	col := usageCols[group]
	if col == "" {
		return nil, errors.New("bad group")
	}
	// Rows logged before the unit columns existed are told apart by what they were. System One is "systemone" (always, it never had units). X search is a "service". An
	// image, a song or a transcription is counted the way the gateway bills a request that names no amount: one
	// image, one song, a nominal 60 seconds (an estimate: a request for several images is counted as one). Speech
	// and video have no such default, so those rows are "legacy": no model prices them, but they leave the text
	// side, so their rupiah are not mistaken for chat spend.
	rows, err := s.db.Query(fmt.Sprintf(`SELECT k, u, COALESCE(SUM(n),0), COALESCE(SUM(cost),0), COALESCE(SUM(in_tok),0), COALESCE(SUM(out_tok),0), COALESCE(SUM(cached_tok),0), COALESCE(SUM(rtk_saved),0) FROM (
		SELECT %s k, cost, in_tok, out_tok, cached_tok, rtk_saved,
		CASE WHEN unit IS NOT NULL AND unit!='' THEN unit
			WHEN path LIKE '/v1/systemone%%' THEN 'systemone'
			WHEN path LIKE '/v1/rerank%%' THEN 'rerank'
			WHEN model='x/search' THEN 'service'
			WHEN path LIKE '/v1/images%%' THEN 'image'
			WHEN path LIKE '/v1/music%%' THEN 'song'
			WHEN path LIKE '/v1/audio/transcriptions%%' THEN 'second'
			WHEN path LIKE '/v1/audio/%%' OR path LIKE '/v1/videos%%' THEN 'legacy'
			ELSE '' END u,
		CASE WHEN unit IS NOT NULL AND unit!='' THEN COALESCE(units,0)
			WHEN model='x/search' THEN 1
			WHEN path LIKE '/v1/images%%' OR path LIKE '/v1/music%%' THEN 1
			WHEN path LIKE '/v1/audio/transcriptions%%' THEN 60
			ELSE 0 END n
		FROM requests WHERE ts>=? AND ok=1 AND (?='' OR client=?) AND (?='' OR preset=?)) WHERE u!='' GROUP BY k, u`,
		col), since.UnixMilli(), client, client, preset, preset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]UnitSpend{}
	for rows.Next() {
		var k sql.NullString
		var u UnitSpend
		if err := rows.Scan(&k, &u.Unit, &u.Units, &u.Cost, &u.InTok, &u.OutTok, &u.CachedTok, &u.RTKSaved); err != nil {
			return nil, err
		}
		out[k.String] = append(out[k.String], u)
	}
	return out, rows.Err()
}

// Usage groups requests. group is one of client, model, upstream, preset, key, hour, minute, day, or
// preset_model (one row per preset and model, which is the usage drill-down's last level). client and preset
// filter the rows ("" = no filter).
func (s *Store) Usage(group string, since time.Time, client, preset string) ([]UsageRow, error) {
	col := usageCols[group]
	if col == "" {
		return nil, errors.New("bad group")
	}
	rows, err := s.db.Query(fmt.Sprintf(`SELECT %s k, COUNT(*), COUNT(*)-COALESCE(SUM(ok),0), COALESCE(SUM(in_tok),0),
		COALESCE(SUM(out_tok),0), COALESCE(SUM(cached_tok),0), COALESCE(SUM(cost),0), COALESCE(AVG(latency_ms),0), COALESCE(SUM(rtk_saved),0)
		FROM requests WHERE ts>=? AND (?='' OR client=?) AND (?='' OR preset=?) GROUP BY k ORDER BY k`,
		col), since.UnixMilli(), client, client, preset, preset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	p99 := s.latencyP99(col, since, client, preset)
	out := []UsageRow{}
	for rows.Next() {
		var u UsageRow
		var k sql.NullString
		if err := rows.Scan(&k, &u.Requests, &u.Errors, &u.InTok, &u.OutTok, &u.Cached, &u.Cost, &u.AvgLat, &u.RTKSaved); err != nil {
			return nil, err
		}
		u.Key = k.String
		u.P99Lat = p99[u.Key]
		switch group {
		case "client":
			u.Client = u.Key
		case "model":
			u.Model = u.Key
		case "preset":
			u.Preset = u.Key
		case "key":
			u.APIKey = u.Key
		case "preset_model":
			if p, m, ok := strings.Cut(u.Key, "|"); ok {
				u.Preset, u.Model = p, m
			}
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// latencyP99 returns the 99th percentile of the total time of the answered calls per group (col is a
// usageCols expression). An average hides the slow tail, so the usage tables show this instead. SQLite has no
// percentile, so the times are read and sorted here.
func (s *Store) latencyP99(col string, since time.Time, client, preset string) map[string]int {
	rows, err := s.db.Query(fmt.Sprintf(`SELECT %s k, latency_ms FROM requests
		WHERE ts>=? AND ok=1 AND latency_ms>0 AND (?='' OR client=?) AND (?='' OR preset=?)`, col),
		since.UnixMilli(), client, client, preset, preset)
	if err != nil {
		return nil
	}
	defer rows.Close()
	by := map[string][]int{}
	for rows.Next() {
		var k sql.NullString
		var ms int
		if rows.Scan(&k, &ms) != nil {
			break
		}
		by[k.String] = append(by[k.String], ms)
	}
	out := make(map[string]int, len(by))
	for k, v := range by {
		out[k] = P99(v)
	}
	return out
}

// P99 is the 99th percentile (nearest rank) of a list of times; 0 for an empty list. It sorts v.
func P99(v []int) int {
	if len(v) == 0 {
		return 0
	}
	sort.Ints(v)
	return v[(len(v)*99+99)/100-1]
}

// ModelUsageRow is one model's traffic over a window, split by billing kind.
type ModelUsageRow struct {
	Model    string
	Billing  string
	Requests int
	InTok    int64
	OutTok   int64
	Cached   int64
	Cost     float64 // IDR at catalog prices
}

// ModelUsage aggregates a client's traffic per model and billing kind over the
// window. Only successful requests count: a failed attempt never reached the
// model, so it was never billed.
func (s *Store) ModelUsage(since time.Time, client string) ([]ModelUsageRow, error) {
	rows, err := s.db.Query(`SELECT model, billing, COUNT(*), COALESCE(SUM(in_tok),0), COALESCE(SUM(out_tok),0), COALESCE(SUM(cached_tok),0), COALESCE(SUM(cost),0)
		FROM requests WHERE ts>=? AND ok=1 AND model!='' AND (?='' OR client=?) GROUP BY model, billing`, since.UnixMilli(), client, client)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ModelUsageRow{}
	for rows.Next() {
		var r ModelUsageRow
		var m, b sql.NullString
		if err := rows.Scan(&m, &b, &r.Requests, &r.InTok, &r.OutTok, &r.Cached, &r.Cost); err != nil {
			return nil, err
		}
		r.Model, r.Billing = m.String, b.String
		out = append(out, r)
	}
	return out, rows.Err()
}

// ProviderUsageRow aggregates traffic attributed to one upstream provider.
type ProviderUsageRow struct {
	Provider string  `json:"provider"`
	Requests int     `json:"requests"`
	Errors   int     `json:"errors"`
	InTok    int64   `json:"in_tok"`
	OutTok   int64   `json:"out_tok"`
	CostUSD  float64 `json:"cost_usd"`
}

// ProviderUsage aggregates request counts, errors, tokens, and USD spend per provider since `since`.
func (s *Store) ProviderUsage(since time.Time, knownProviders []string, bareProvider string) (map[string]ProviderUsageRow, error) {
	rows, err := s.db.Query(`SELECT upstream, model, COUNT(*), SUM(CASE WHEN ok=0 THEN 1 ELSE 0 END), COALESCE(SUM(in_tok),0), COALESCE(SUM(out_tok),0), COALESCE(SUM(cost),0)
		FROM requests WHERE ts>=? GROUP BY upstream, model`, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	known := make(map[string]bool, len(knownProviders))
	for _, p := range knownProviders {
		known[p] = true
	}
	resolve := func(up, model string) string {
		if up == "local" {
			return "local"
		}
		if p, _, ok := strings.Cut(model, "/"); ok && known[p] {
			return p
		}
		if p, _, ok := strings.Cut(up, "/"); ok && known[p] {
			return p
		}
		if bareProvider != "" {
			return bareProvider
		}
		if p, _, ok := strings.Cut(up, "/"); ok && p != "" {
			return p
		}
		return "unknown"
	}
	out := map[string]ProviderUsageRow{}
	for rows.Next() {
		var up, model sql.NullString
		var reqs, errs int
		var inTok, outTok int64
		var cost float64
		if err := rows.Scan(&up, &model, &reqs, &errs, &inTok, &outTok, &cost); err != nil {
			return nil, err
		}
		pid := resolve(up.String, model.String)
		cur := out[pid]
		cur.Provider = pid
		cur.Requests += reqs
		cur.Errors += errs
		cur.InTok += inTok
		cur.OutTok += outTok
		cur.CostUSD += cost
		out[pid] = cur
	}
	return out, rows.Err()
}

// RecentRow is a request for the log view.
type RecentRow struct {
	TS        int64   `json:"ts"`
	Client    string  `json:"client"`
	Preset    string  `json:"preset"`
	Requested string  `json:"requested"`
	Model     string  `json:"model"`
	Upstream  string  `json:"upstream"`
	Status    int     `json:"status"`
	OK        bool    `json:"ok"`
	LatencyMS int     `json:"latency_ms"`
	TTFTMS    int     `json:"ttft_ms"`
	InTok     int     `json:"in_tok"`
	OutTok    int     `json:"out_tok"`
	Cost      float64 `json:"cost_usd"`
	Billing   string  `json:"billing"`
	Attempt   int     `json:"attempt"`
	RTKSaved  int     `json:"rtk_saved"`
	Err       string  `json:"err"`
}

// Recent returns the newest rows first.
func (s *Store) Recent(limit int, client string) ([]RecentRow, error) {
	rows, err := s.db.Query(`SELECT ts,client,preset,requested,model,upstream,status,ok,latency_ms,ttft_ms,in_tok,out_tok,cost,billing,attempt,rtk_saved,err FROM requests WHERE (?='' OR client=?) ORDER BY id DESC LIMIT ?`, client, client, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RecentRow{}
	for rows.Next() {
		var r RecentRow
		var ok int
		var cl, sh, rq, mo, up, bi, er sql.NullString
		if err := rows.Scan(&r.TS, &cl, &sh, &rq, &mo, &up, &r.Status, &ok, &r.LatencyMS, &r.TTFTMS, &r.InTok, &r.OutTok, &r.Cost, &bi, &r.Attempt, &r.RTKSaved, &er); err != nil {
			return nil, err
		}
		r.Client, r.Preset, r.Requested, r.Model, r.Upstream, r.Billing, r.Err = cl.String, sh.String, rq.String, mo.String, up.String, bi.String, er.String
		r.OK = ok == 1
		out = append(out, r)
	}
	return out, rows.Err()
}

// CallRow is one model call for the usage page's trace.
type CallRow struct {
	TS       int64   `json:"ts"`
	Client   string  `json:"client"`
	Preset   string  `json:"preset"`
	Model    string  `json:"model"`
	OK       bool    `json:"ok"`
	Status   int     `json:"status"`
	InTok    int64   `json:"in_tok"`
	OutTok   int64   `json:"out_tok"`
	Cached   int64   `json:"cached_tok"`
	RTKSaved int64   `json:"rtk_saved"`
	Cost     float64 `json:"cost_usd"`
	// LatencyMS is the call's own total time, from request to the last byte.
	LatencyMS int `json:"latency_ms"`
}

// Calls returns the newest limit calls since the given time, newest first. client and preset filter the rows
// ("" = no filter).
func (s *Store) Calls(since time.Time, client, preset string, limit int) ([]CallRow, error) {
	rows, err := s.db.Query(`SELECT ts,client,preset,model,ok,status,in_tok,out_tok,cached_tok,rtk_saved,cost,latency_ms FROM requests
		WHERE ts>=? AND (?='' OR client=?) AND (?='' OR preset=?) ORDER BY ts DESC, id DESC LIMIT ?`,
		since.UnixMilli(), client, client, preset, preset, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CallRow{}
	for rows.Next() {
		var r CallRow
		var ok int
		var cl, sh, mo sql.NullString
		var in, outT, ca, rtk sql.NullInt64
		var st, lat sql.NullInt64
		var cost sql.NullFloat64
		if err := rows.Scan(&r.TS, &cl, &sh, &mo, &ok, &st, &in, &outT, &ca, &rtk, &cost, &lat); err != nil {
			return nil, err
		}
		r.Client, r.Preset, r.Model, r.OK = cl.String, sh.String, mo.String, ok == 1
		r.Status, r.InTok, r.OutTok, r.Cached, r.RTKSaved, r.Cost = int(st.Int64), in.Int64, outT.Int64, ca.Int64, rtk.Int64, cost.Float64
		r.LatencyMS = int(lat.Int64)
		out = append(out, r)
	}
	return out, rows.Err()
}

// Purge deletes request rows older than the retention and expired sessions/jobs.
func (s *Store) Purge(retentionDays int) {
	cut := time.Now().AddDate(0, 0, -retentionDays).UnixMilli()
	_, _ = s.db.Exec(`DELETE FROM requests WHERE ts<?`, cut)
	_, _ = s.db.Exec(`DELETE FROM model_events WHERE ts<?`, cut)
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE exp<?`, time.Now().Unix())
	_, _ = s.db.Exec(`DELETE FROM jobs WHERE ts<?`, time.Now().AddDate(0, 0, -3).Unix())
}

// ---- sessions ----

// PutSession stores a login session by token hash.
func (s *Store) PutSession(idHash string, exp time.Time, ip, ua string) {
	now := time.Now().Unix()
	_, _ = s.db.Exec(`INSERT OR REPLACE INTO sessions(id,exp,ip,ua,created,last_refresh) VALUES(?,?,?,?,?,?)`, idHash, exp.Unix(), ip, ua, now, now)
}

// sessionRefreshEvery is how often a used session is written back: a sliding
// window that wrote on every request would turn each panel poll into a write.
const sessionRefreshEvery = time.Hour

// SessionTouch checks a session and slides its window. A session lives until
// ttl after its last use (renewed at most hourly) and never past maxAge after
// it was created. It returns the session's expiry and whether the window just
// moved, in which case the caller must re-issue the cookie with the new expiry.
// An expired or unknown session is deleted and reported invalid.
func (s *Store) SessionTouch(idHash string, ttl, maxAge time.Duration) (exp time.Time, renewed, ok bool) {
	var e, created, last sql.NullInt64
	if err := s.db.QueryRow(`SELECT exp, created, last_refresh FROM sessions WHERE id=?`, idHash).Scan(&e, &created, &last); err != nil {
		return time.Time{}, false, false
	}
	now := time.Now()
	hardEnd := time.Unix(created.Int64, 0).Add(maxAge)
	if e.Int64 <= now.Unix() || !hardEnd.After(now) {
		s.DeleteSession(idHash)
		return time.Time{}, false, false
	}
	exp = time.Unix(e.Int64, 0)
	lastRefresh := last.Int64
	if !last.Valid {
		lastRefresh = created.Int64
	}
	if now.Sub(time.Unix(lastRefresh, 0)) < sessionRefreshEvery {
		return exp, false, true
	}
	next := now.Add(ttl)
	if next.After(hardEnd) {
		next = hardEnd
	}
	if _, err := s.db.Exec(`UPDATE sessions SET exp=?, last_refresh=? WHERE id=?`, next.Unix(), now.Unix(), idHash); err != nil {
		return exp, false, true
	}
	return next, true, true
}

// SessionValid reports whether the session exists and is unexpired.
func (s *Store) SessionValid(idHash string) bool {
	var exp int64
	if err := s.db.QueryRow(`SELECT exp FROM sessions WHERE id=?`, idHash).Scan(&exp); err != nil {
		return false
	}
	return exp > time.Now().Unix()
}

// DeleteSession removes one session.
func (s *Store) DeleteSession(idHash string) {
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE id=?`, idHash)
}

// DeleteAllSessions logs everyone out.
func (s *Store) DeleteAllSessions() { _, _ = s.db.Exec(`DELETE FROM sessions`) }

// SessionCount returns active sessions.
func (s *Store) SessionCount() int {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE exp>?`, time.Now().Unix()).Scan(&n)
	return n
}

// ---- async jobs (video) ----

// PutJob remembers which upstream owns an async job id.
func (s *Store) PutJob(id, upstream string) {
	_, _ = s.db.Exec(`INSERT OR REPLACE INTO jobs(id,upstream,ts) VALUES(?,?,?)`, id, upstream, time.Now().Unix())
}

// Job returns the upstream that owns a job id.
func (s *Store) Job(id string) (string, bool) {
	var u string
	if err := s.db.QueryRow(`SELECT upstream FROM jobs WHERE id=?`, id).Scan(&u); err != nil {
		return "", false
	}
	return u, true
}

// ---- kv ----

// KVGet reads a value.
func (s *Store) KVGet(k string) string {
	var v string
	_ = s.db.QueryRow(`SELECT v FROM kv WHERE k=?`, k).Scan(&v)
	return v
}

// KVSet writes a value.
func (s *Store) KVSet(k, v string) {
	_, _ = s.db.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, k, v)
}

// KVDel removes a value.
func (s *Store) KVDel(k string) { _, _ = s.db.Exec(`DELETE FROM kv WHERE k=?`, k) }

// ---- clients (the apps, their keys and presets; ADR 0037) ----

const clientsKey = "clients"

// Clients returns the clients as JSON, and whether any were ever saved.
func (s *Store) Clients() (string, bool) {
	var v string
	if err := s.db.QueryRow(`SELECT v FROM kv WHERE k=?`, clientsKey).Scan(&v); err != nil {
		return "", false
	}
	return v, true
}

// SetClients replaces the clients.
func (s *Store) SetClients(raw string) error {
	_, err := s.db.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, clientsKey, raw)
	return err
}

// ---- config history (the saved versions of xellter.yaml) ----

// AddHistory keeps one saved version of the config; only the newest 50 are kept.
func (s *Store) AddHistory(id string, yaml []byte) {
	_, _ = s.db.Exec(`INSERT OR REPLACE INTO config_history(id, yaml) VALUES(?,?)`, id, string(yaml))
	_, _ = s.db.Exec(`DELETE FROM config_history WHERE id NOT IN (SELECT id FROM config_history ORDER BY id DESC LIMIT 50)`)
}

// HasHistory reports whether a version with this id is kept.
func (s *Store) HasHistory(id string) bool {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM config_history WHERE id=?`, id).Scan(&n)
	return n > 0
}

// ListHistory returns the ids of the kept versions, newest first.
func (s *Store) ListHistory() []string {
	rows, err := s.db.Query(`SELECT id FROM config_history ORDER BY id DESC`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}

// GetHistory returns one kept version.
func (s *Store) GetHistory(id string) ([]byte, error) {
	var y string
	if err := s.db.QueryRow(`SELECT yaml FROM config_history WHERE id=?`, id).Scan(&y); err != nil {
		return nil, err
	}
	return []byte(y), nil
}

// ---- effort refusals (the models that answer HTTP 400 to a reasoning effort) ----

// EffortFact is one remembered refusal: one model refuses one reasoning effort.
//
// The table exists so a restart does not make the next request fail again. A refusal is kept whatever its
// age: it is a property of the API's parameter validation, not a passing mood. (The table once held what a
// model did with an effort too; those rows are ignored on load, ADR 0028.)
type EffortFact struct {
	Model   string `json:"model"`
	Level   string `json:"level"`
	Verdict string `json:"verdict"` // rejects
	At      int64  `json:"at"`      // unix seconds
}

// SaveEffortFacts replaces the stored refusals with what the caller holds, in one transaction.
func (s *Store) SaveEffortFacts(facts []EffortFact) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM effort_facts`); err != nil {
		return err
	}
	ins, err := tx.Prepare(`INSERT INTO effort_facts(model,level,verdict,at) VALUES(?,?,?,?)`)
	if err != nil {
		return err
	}
	defer ins.Close()
	for _, f := range facts {
		if _, err := ins.Exec(f.Model, f.Level, f.Verdict, f.At); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// EffortFacts returns the stored refusals.
func (s *Store) EffortFacts() []EffortFact {
	rows, err := s.db.Query(`SELECT model,level,verdict,at FROM effort_facts WHERE verdict='rejects'`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var facts []EffortFact
	for rows.Next() {
		var f EffortFact
		if err := rows.Scan(&f.Model, &f.Level, &f.Verdict, &f.At); err != nil {
			break
		}
		facts = append(facts, f)
	}
	return facts
}

// ---- benchmark scores (mapped from public leaderboards, see package bench) ----

// BenchRow is one published score of one catalog model in one arena. A model has several rows: one per
// leaderboard it appears on (text, webdev, agent, text_to_image, swebench, ...).
type BenchRow struct {
	Value   float64 `json:"value"` // 0..1, higher is better
	Rating  float64 `json:"rating"`
	Lo      float64 `json:"lo"`
	Hi      float64 `json:"hi"`
	Arena   string  `json:"arena"`
	Matched string  `json:"matched"`
	Date    string  `json:"date"`
	Votes   float64 `json:"votes"`
}

// ReplaceBench swaps the whole score table.
func (s *Store) ReplaceBench(rows []BenchRow, model string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM bench WHERE model=?`, model); err != nil {
		tx.Rollback()
		return err
	}
	for _, r := range rows {
		if _, err := tx.Exec(`INSERT INTO bench(model,arena,value,rating,lo,hi,matched,date,votes) VALUES(?,?,?,?,?,?,?,?,?)
			ON CONFLICT(model,arena) DO UPDATE SET value=excluded.value, rating=excluded.rating, lo=excluded.lo, hi=excluded.hi,
			matched=excluded.matched, date=excluded.date, votes=excluded.votes`,
			model, r.Arena, r.Value, r.Rating, r.Lo, r.Hi, r.Matched, r.Date, r.Votes); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// ReplaceAllBench swaps every stored score in one transaction.
func (s *Store) ReplaceAllBench(byModel map[string][]BenchRow) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM bench`); err != nil {
		tx.Rollback()
		return err
	}
	for model, rows := range byModel {
		for _, r := range rows {
			if _, err := tx.Exec(`INSERT INTO bench(model,arena,value,rating,lo,hi,matched,date,votes) VALUES(?,?,?,?,?,?,?,?,?)`,
				model, r.Arena, r.Value, r.Rating, r.Lo, r.Hi, r.Matched, r.Date, r.Votes); err != nil {
				tx.Rollback()
				return err
			}
		}
	}
	return tx.Commit()
}

// Bench returns the stored scores, grouped model -> arena -> row.
func (s *Store) Bench() (map[string]map[string]BenchRow, error) {
	rows, err := s.db.Query(`SELECT model,arena,value,rating,lo,hi,matched,date,votes FROM bench`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]BenchRow{}
	for rows.Next() {
		var m string
		var r BenchRow
		var matched, date sql.NullString
		if err := rows.Scan(&m, &r.Arena, &r.Value, &r.Rating, &r.Lo, &r.Hi, &matched, &date, &r.Votes); err != nil {
			return nil, err
		}
		r.Matched, r.Date = matched.String, date.String
		if out[m] == nil {
			out[m] = map[string]BenchRow{}
		}
		out[m][r.Arena] = r
	}
	return out, rows.Err()
}

// SessionUsage is what one session has done so far: the models it used and its token totals. A session is
// pinned to one model, but the rows can span several when a model was evicted mid-session.
type SessionUsage struct {
	Session   string   `json:"session"`
	Client    string   `json:"client"`
	Preset    string   `json:"preset"`
	Models    []string `json:"models"` // most recent last
	Requests  int      `json:"requests"`
	Errors    int      `json:"errors"`
	InTok     int64    `json:"in_tok"`
	OutTok    int64    `json:"out_tok"`
	Cached    int64    `json:"cached_tok"`
	Cost      float64  `json:"cost_usd"`
	FirstTS   int64    `json:"first_ts"`
	LastTS    int64    `json:"last_ts"`
	LastModel string   `json:"last_model"`
}

// Session reads one session's traffic for a client.
func (s *Store) Session(client, session string) (*SessionUsage, error) {
	rows, err := s.db.Query(`SELECT preset, model, ok, in_tok, out_tok, cached_tok, cost, ts FROM requests
		WHERE client=? AND session=? AND session!='' ORDER BY ts`, client, session)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	u := &SessionUsage{Session: session, Client: client}
	seen := map[string]bool{}
	for rows.Next() {
		var preset, model sql.NullString
		var ok, in, out, cached int64
		var cost float64
		var ts int64
		if err := rows.Scan(&preset, &model, &ok, &in, &out, &cached, &cost, &ts); err != nil {
			return nil, err
		}
		if u.Preset == "" {
			u.Preset = preset.String // the session's preset: one per session, even if the model was evicted
		}
		u.Requests++
		if ok == 0 {
			u.Errors++
		}
		u.InTok += in
		u.OutTok += out
		u.Cached += cached
		u.Cost += cost
		if u.FirstTS == 0 {
			u.FirstTS = ts
		}
		u.LastTS = ts
		if model.String != "" && model.String != u.LastModel {
			if !seen[model.String] {
				seen[model.String] = true
				u.Models = append(u.Models, model.String)
			}
			u.LastModel = model.String
		}
	}
	if u.Requests == 0 {
		return nil, nil
	}
	return u, rows.Err()
}

// ---- lost-database marker ----

// lostMarker is the file that records that the database existed. It sits next
// to the database but outside it, so deleting the database alone leaves the
// marker behind and the loss is visible.
const lostMarker = "xellter.db.marker"

// checkLost reports a database that was lost: the marker says there was one,
// and the database in front of it holds no request at all. That is what a
// deleted-and-recreated file looks like, and it must not pass silently.
func checkLost(dir string, db *sql.DB) error {
	marker := filepath.Join(dir, lostMarker)
	st, err := os.Stat(marker)
	if err != nil {
		if os.IsNotExist(err) {
			// The first run: record that the database is now the real one.
			return writeMarker(marker)
		}
		return err
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM requests`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	// The database is empty but the marker says it was not. The rows are gone.
	// The service still starts: the owner may have emptied it on purpose, and a
	// gateway that refuses to start is a worse outcome than a warning.
	log.Printf("xellter: the request log in %s is empty but the database existed since %s: the history was lost (the database file was deleted or replaced)",
		dir, st.ModTime().Format(time.RFC3339))
	return writeMarker(marker)
}

// writeMarker records the database's creation time, so a later loss is dated.
func writeMarker(path string) error {
	if err := os.WriteFile(path, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600); err != nil {
		return err
	}
	return nil
}

// ---- model events: when a model was taken out of a preset, and why ----

// ModelEvent is one time a model was taken out of a preset (ADR 0029).
type ModelEvent struct {
	TS      int64  `json:"ts"` // unix milliseconds
	Client  string `json:"client"`
	Preset  string `json:"preset"`
	Model   string `json:"model"`
	Kind    string `json:"kind"` // errors | slow | unreliable
	Reason  string `json:"reason"`
	Until   int64  `json:"until"` // unix milliseconds
	Strikes int    `json:"strikes"`
}

// AddModelEvent records that a model was taken out of a preset.
func (s *Store) AddModelEvent(e ModelEvent) {
	_, _ = s.db.Exec(`INSERT INTO model_events(ts,client,preset,model,kind,reason,until_ts,strikes) VALUES(?,?,?,?,?,?,?,?)`,
		e.TS, e.Client, e.Preset, e.Model, e.Kind, e.Reason, e.Until, e.Strikes)
}

// ModelEvents lists the latest events of one preset, newest first.
func (s *Store) ModelEvents(client, preset string, limit int) []ModelEvent {
	rows, err := s.db.Query(`SELECT ts,client,preset,model,kind,reason,until_ts,strikes FROM model_events
		WHERE client=? AND preset=? ORDER BY ts DESC LIMIT ?`, client, preset, limit)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []ModelEvent
	for rows.Next() {
		var e ModelEvent
		if rows.Scan(&e.TS, &e.Client, &e.Preset, &e.Model, &e.Kind, &e.Reason, &e.Until, &e.Strikes) != nil {
			break
		}
		out = append(out, e)
	}
	return out
}

// PresetModelStat is how one model did in one preset over a period: what the health rules look at, shown in the panel.
type PresetModelStat struct {
	Model     string  `json:"model"`
	Requests  int     `json:"requests"`
	Failed    int     `json:"failed"`
	FailPct   float64 `json:"fail_pct"`
	TTFTp50MS int     `json:"ttft_p50_ms"` // median wait for the first token of the streamed answers; 0 = no data
	TTFTp90MS int     `json:"ttft_p90_ms"`
}

// PresetStats returns, per model, the requests of one preset since the given time. A request the caller
// cancelled is not counted: it says nothing about the model.
func (s *Store) PresetStats(client, preset string, since time.Time) map[string]*PresetModelStat {
	rows, err := s.db.Query(`SELECT model, ok, ttft_ms, stream FROM requests
		WHERE client=? AND preset=? AND ts>=? AND path LIKE '/v1/%' AND COALESCE(err,'') NOT LIKE 'cancelled%'`,
		client, preset, since.UnixMilli())
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := map[string]*PresetModelStat{}
	waits := map[string][]int{}
	for rows.Next() {
		var model string
		var ok, stream int
		var ttft int
		if rows.Scan(&model, &ok, &ttft, &stream) != nil {
			break
		}
		st := out[model]
		if st == nil {
			st = &PresetModelStat{Model: model}
			out[model] = st
		}
		st.Requests++
		if ok == 0 {
			st.Failed++
		} else if stream == 1 && ttft > 0 {
			waits[model] = append(waits[model], ttft)
		}
	}
	for m, st := range out {
		st.FailPct = float64(int(1000*float64(st.Failed)/float64(st.Requests)+0.5)) / 10
		if w := waits[m]; len(w) > 0 {
			sort.Ints(w)
			st.TTFTp50MS = w[len(w)/2]
			st.TTFTp90MS = w[min(len(w)-1, int(float64(len(w))*0.9))]
		}
	}
	return out
}

// WaitStat is how fast a model starts answering, measured over a period.
type WaitStat struct {
	Streams int     // streamed answers with a first-token time
	Total   int     // all requests, failures included
	Failed  int     // failures of the model (not a caller that left)
	P50MS   float64 // median wait for the first token
}

// WaitStats measures, for every model, how long its streamed chat answers took to start since the given time.
// The result has one entry per "client/preset/model" and one per "*/*/model" over all clients, so a caller can
// fall back to what the other clients saw when one client has too little traffic of its own.
func (s *Store) WaitStats(since time.Time) map[string]*WaitStat {
	rows, err := s.db.Query(`SELECT client, preset, model, ok, ttft_ms, stream FROM requests
		WHERE ts>=? AND preset!='' AND path LIKE '/v1/%' AND COALESCE(err,'') NOT LIKE 'cancelled%'`, since.UnixMilli())
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := map[string]*WaitStat{}
	waits := map[string][]int{}
	add := func(key string, ok, stream, ttft int) {
		st := out[key]
		if st == nil {
			st = &WaitStat{}
			out[key] = st
		}
		st.Total++
		if ok == 0 {
			st.Failed++
		} else if stream == 1 && ttft > 0 {
			st.Streams++
			waits[key] = append(waits[key], ttft)
		}
	}
	for rows.Next() {
		var client, preset, model string
		var ok, ttft, stream int
		if rows.Scan(&client, &preset, &model, &ok, &ttft, &stream) != nil {
			break
		}
		add(client+"/"+preset+"/"+model, ok, stream, ttft)
		add("*/*/"+model, ok, stream, ttft)
	}
	for k, w := range waits {
		sort.Ints(w)
		out[k].P50MS = float64(w[len(w)/2])
	}
	return out
}

// SearchSummary is the X search service over a window: it is a service, not a
// model, so it has no tokens and gets its own summary.
type SearchSummary struct {
	Calls   int     `json:"calls"`    // every call the client made
	OK      int     `json:"ok"`       // answered and charged
	Failed  int     `json:"failed"`   // gave up after the retries; not charged
	Retries int     `json:"retries"`  // extra attempts spent on 503/429, all free
	Cost    float64 `json:"cost_usd"` // what the successful calls were worth
	AvgMS   int     `json:"avg_ms"`   // mean latency of the successful calls
	Model   string  `json:"model"`    // the model the upstream reported on the newest call that named one
	LastTS  int64   `json:"last_ts"`  // newest call, unix ms
}

// Search summarises the x/search rows of one client ("" = all) since a time.
func (s *Store) Search(since time.Time, client string) (SearchSummary, error) {
	var o SearchSummary
	var avg sql.NullFloat64
	var last sql.NullInt64
	err := s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(ok),0), COALESCE(SUM(CASE WHEN attempt>1 THEN attempt-1 ELSE 0 END),0),
		COALESCE(SUM(cost),0), AVG(CASE WHEN ok=1 THEN latency_ms END), MAX(ts)
		FROM requests WHERE ts>=? AND model='x/search' AND (?='' OR client=?)`, since.UnixMilli(), client, client).
		Scan(&o.Calls, &o.OK, &o.Retries, &o.Cost, &avg, &last)
	if err != nil {
		return o, err
	}
	o.Failed = o.Calls - o.OK
	o.AvgMS = int(avg.Float64)
	o.LastTS = last.Int64
	var m sql.NullString
	if err := s.db.QueryRow(`SELECT upstream_model FROM requests WHERE ts>=? AND model='x/search' AND upstream_model!='' AND upstream_model IS NOT NULL
		AND (?='' OR client=?) ORDER BY ts DESC LIMIT 1`, since.UnixMilli(), client, client).Scan(&m); err != nil && err != sql.ErrNoRows {
		return o, err
	}
	o.Model = m.String
	return o, nil
}

// ---- balance history ----

// LogBalance records the balance of an account as its provider reported it. Samples older than 100 days are dropped.
func (s *Store) LogBalance(account string, idr float64, at time.Time) {
	_, _ = s.db.Exec(`INSERT INTO balance_log(ts,account,idr) VALUES(?,?,?)`, at.UnixMilli(), account, idr)
	_, _ = s.db.Exec(`DELETE FROM balance_log WHERE ts<?`, at.AddDate(0, 0, -100).UnixMilli())
}

// BalanceMove is what an account's balance did over a window, from consecutive samples: Spent is the sum of the
// drops, ToppedUp the sum of the rises. A top-up between two samples hides what was spent in that gap, so Spent is
// a floor. Samples is how many readings the window held (the one just before it included), Covered how much of
// the window they span.
type BalanceMove struct {
	Spent    float64       `json:"spent_usd"`
	ToppedUp float64       `json:"topped_up_usd"`
	Samples  int           `json:"samples"`
	Covered  time.Duration `json:"covered_ns"`
}

// BalanceMove sums the balance moves of an account since t.
func (s *Store) BalanceMove(account string, since time.Time) (BalanceMove, error) {
	var m BalanceMove
	// the reading just before the window is the baseline for the first drop
	rows, err := s.db.Query(`SELECT ts, idr FROM (
SELECT ts, idr FROM balance_log WHERE account=? AND ts<? ORDER BY ts DESC LIMIT 1)
UNION ALL SELECT ts, idr FROM balance_log WHERE account=? AND ts>=? ORDER BY ts`, account, since.UnixMilli(), account, since.UnixMilli())
	if err != nil {
		return m, err
	}
	defer rows.Close()
	var prev, first, last float64
	for rows.Next() {
		var ts int64
		var idr float64
		if err := rows.Scan(&ts, &idr); err != nil {
			return m, err
		}
		if m.Samples == 0 {
			first = float64(ts)
		} else if d := idr - prev; d < 0 {
			m.Spent -= d
		} else {
			m.ToppedUp += d
		}
		prev, last = idr, float64(ts)
		m.Samples++
	}
	m.Covered = time.Duration(last-first) * time.Millisecond
	return m, rows.Err()
}

// PaygCost is the catalog cost of the paid-from-balance requests of the given keys since t.
func (s *Store) PaygCost(keys []string, since time.Time) (float64, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	args := []any{since.UnixMilli()}
	for _, k := range keys {
		args = append(args, k)
	}
	q := `SELECT COALESCE(SUM(cost),0) FROM requests WHERE ts>=? AND billing='payg' AND upstream IN (?` + strings.Repeat(",?", len(keys)-1) + `)`
	var c float64
	err := s.db.QueryRow(q, args...).Scan(&c)
	return c, err
}
