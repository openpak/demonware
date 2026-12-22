package ctr

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/openpak/demonware/lobby"
	"github.com/openpak/demonware/redact"
	"github.com/openpak/demonware/wire"
)

// Service 4 (bdStats): Crash Team Racing Nitro-Fueled online leaderboards.
// Supports Time Trial leaderboards (CTimeTrialLeaderboardStatsInfo: base + str[4]),
// Online/Track leaderboards (COctaneLeaderboardStatsInfo: base + u32 driver hash),
// and Championship/Nitro leaderboards (plain bdStatsInfo). Higher rating = better rank (1-based).
const (
	svcStats = 4

	statWriteMax     = 0
	statWriteMin     = 1
	statWriteAdd     = 2
	statWriteReplace = 3

	extraNone = 0
	extraU32  = 1
	extraStr  = 2

	maxLeaderboardRead = 100
)

const leaderboardSchema = `
CREATE TABLE IF NOT EXISTS ctr_leaderboards (
  board_id    bigint NOT NULL,
  entity_id   bigint NOT NULL,
  rating      bigint NOT NULL,
  entity_name text   NOT NULL DEFAULT '',
  extra_kind  smallint NOT NULL DEFAULT 0,
  extra_u32   bigint NOT NULL DEFAULT 0,
  extra_str   text   NOT NULL DEFAULT '',
  updated_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (board_id, entity_id)
);
CREATE INDEX IF NOT EXISTS ctr_leaderboards_rank_idx
  ON ctr_leaderboards (board_id, rating DESC, updated_at ASC, entity_id ASC);`

type lbKey struct {
	board  uint32
	entity uint64
}

type lbEntry struct {
	board     uint32
	entity    uint64
	rating    int64
	name      string
	extraKind int16
	extraU32  uint32
	extraStr  string
	updated   time.Time
}

type rankedEntry struct {
	lbEntry
	rank uint64
}

type leaderboards struct {
	db  *pgxpool.Pool
	now func() time.Time

	mu   sync.Mutex
	rows map[lbKey]lbEntry
}

func newLeaderboards(db *pgxpool.Pool, now func() time.Time) (*leaderboards, error) {
	if now == nil {
		now = time.Now
	}
	l := &leaderboards{db: db, now: now, rows: map[lbKey]lbEntry{}}
	if db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := db.Exec(ctx, leaderboardSchema); err != nil {
			return nil, err
		}
	}
	return l, nil
}

// EraseLeaderboards removes all leaderboard rows for the given online IDs (account erasure).
func EraseLeaderboards(ctx context.Context, db *pgxpool.Pool, onlineIDs []uint64) (int, error) {
	if db == nil || len(onlineIDs) == 0 {
		return 0, nil
	}
	ids := make([]int64, 0, len(onlineIDs))
	for _, id := range onlineIDs {
		ids = append(ids, int64(id))
	}
	tag, err := db.Exec(ctx, `DELETE FROM ctr_leaderboards WHERE entity_id = ANY($1)`, ids)
	return int(tag.RowsAffected()), err
}

func applyWrite(cur int64, has bool, writeType byte, incoming int64) (int64, bool) {
	if !has {
		return incoming, true
	}
	switch writeType {
	case statWriteMax:
		if incoming > cur {
			return incoming, true
		}
		return cur, false
	case statWriteMin:
		if incoming < cur {
			return incoming, true
		}
		return cur, false
	case statWriteAdd:
		return cur + incoming, true
	case statWriteReplace:
		return incoming, true
	default:
		if incoming > cur {
			return incoming, true
		}
		return cur, false
	}
}

func (l *leaderboards) upsert(e lbEntry, writeType byte) error {
	now := l.now().UTC()
	e.updated = now
	if l.db == nil {
		l.mu.Lock()
		defer l.mu.Unlock()
		k := lbKey{e.board, e.entity}
		prev, has := l.rows[k]
		next, changed := applyWrite(prev.rating, has, writeType, e.rating)
		if !has || changed {
			e.rating = next
			l.rows[k] = e
		} else if e.name != "" && prev.name != e.name {
			prev.name = e.name
			l.rows[k] = prev
		}
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := l.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var cur int64
	has := true
	err = tx.QueryRow(ctx, `SELECT rating FROM ctr_leaderboards WHERE board_id=$1 AND entity_id=$2 FOR UPDATE`,
		int64(e.board), int64(e.entity)).Scan(&cur)
	if err != nil {
		has = false
	}
	next, changed := applyWrite(cur, has, writeType, e.rating)
	if !has {
		_, err = tx.Exec(ctx, `INSERT INTO ctr_leaderboards
			(board_id, entity_id, rating, entity_name, extra_kind, extra_u32, extra_str, updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			int64(e.board), int64(e.entity), next, e.name, e.extraKind, int64(e.extraU32), e.extraStr, now)
	} else if changed {
		_, err = tx.Exec(ctx, `UPDATE ctr_leaderboards
			SET rating=$3, entity_name=$4, extra_kind=$5, extra_u32=$6, extra_str=$7, updated_at=$8
			WHERE board_id=$1 AND entity_id=$2`,
			int64(e.board), int64(e.entity), next, e.name, e.extraKind, int64(e.extraU32), e.extraStr, now)
	} else if e.name != "" {
		_, err = tx.Exec(ctx, `UPDATE ctr_leaderboards SET entity_name=$3 WHERE board_id=$1 AND entity_id=$2`,
			int64(e.board), int64(e.entity), e.name)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (l *leaderboards) remove(board uint32, entity uint64) error {
	if l.db == nil {
		l.mu.Lock()
		delete(l.rows, lbKey{board, entity})
		l.mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := l.db.Exec(ctx, `DELETE FROM ctr_leaderboards WHERE board_id=$1 AND entity_id=$2`,
		int64(board), int64(entity))
	return err
}

func (l *leaderboards) allRanked(board uint32) ([]rankedEntry, error) {
	if l.db == nil {
		l.mu.Lock()
		var list []lbEntry
		for k, v := range l.rows {
			if k.board == board {
				list = append(list, v)
			}
		}
		l.mu.Unlock()
		sort.Slice(list, func(i, j int) bool {
			if list[i].rating != list[j].rating {
				return list[i].rating > list[j].rating
			}
			if !list[i].updated.Equal(list[j].updated) {
				return list[i].updated.Before(list[j].updated)
			}
			return list[i].entity < list[j].entity
		})
		out := make([]rankedEntry, len(list))
		for i, e := range list {
			out[i] = rankedEntry{lbEntry: e, rank: uint64(i + 1)}
		}
		return out, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := l.db.Query(ctx, `
		SELECT entity_id, rating, entity_name, extra_kind, extra_u32, extra_str, updated_at,
		       ROW_NUMBER() OVER (ORDER BY rating DESC, updated_at ASC, entity_id ASC) AS rnk
		FROM ctr_leaderboards
		WHERE board_id = $1
		ORDER BY rating DESC, updated_at ASC, entity_id ASC`, int64(board))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []rankedEntry
	for rows.Next() {
		var r rankedEntry
		r.board = board
		var eid, eu32, rnk int64
		if err := rows.Scan(&eid, &r.rating, &r.name, &r.extraKind, &eu32, &r.extraStr, &r.updated, &rnk); err != nil {
			return nil, err
		}
		r.entity, r.extraU32, r.rank = uint64(eid), uint32(eu32), uint64(rnk)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (l *leaderboards) byRank(board uint32, start uint64, limit uint32) ([]rankedEntry, error) {
	if limit == 0 || limit > maxLeaderboardRead {
		limit = maxLeaderboardRead
	}
	if start == 0 {
		start = 1
	}
	if l.db == nil {
		all, err := l.allRanked(board)
		if err != nil {
			return nil, err
		}
		off := int(start - 1)
		if off >= len(all) {
			return nil, nil
		}
		return all[off:min(off+int(limit), len(all))], nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := l.db.Query(ctx, `
		WITH ranked AS (
			SELECT entity_id, rating, entity_name, extra_kind, extra_u32, extra_str, updated_at,
			       ROW_NUMBER() OVER (ORDER BY rating DESC, updated_at ASC, entity_id ASC) AS rnk
			FROM ctr_leaderboards WHERE board_id = $1
		)
		SELECT entity_id, rating, entity_name, extra_kind, extra_u32, extra_str, updated_at, rnk
		FROM ranked
		WHERE rnk >= $2
		ORDER BY rnk ASC
		LIMIT $3`, int64(board), int64(start), int(limit))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []rankedEntry
	for rows.Next() {
		var r rankedEntry
		r.board = board
		var eid, eu32, rnk int64
		if err := rows.Scan(&eid, &r.rating, &r.name, &r.extraKind, &eu32, &r.extraStr, &r.updated, &rnk); err != nil {
			return nil, err
		}
		r.entity, r.extraU32, r.rank = uint64(eid), uint32(eu32), uint64(rnk)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (l *leaderboards) byPivot(board uint32, pivot uint64, limit uint32) ([]rankedEntry, error) {
	if limit == 0 || limit > maxLeaderboardRead {
		limit = maxLeaderboardRead
	}
	all, err := l.allRanked(board)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	idx := -1
	for i, e := range all {
		if e.entity == pivot {
			idx = i
			break
		}
	}
	if idx < 0 {
		return all[:min(int(limit), len(all))], nil
	}
	half := int(limit) / 2
	start := max(0, idx-half)
	if start+int(limit) > len(all) {
		start = max(0, len(all)-int(limit))
	}
	return all[start:min(start+int(limit), len(all))], nil
}

func (l *leaderboards) byRating(board uint32, target int64, limit uint32) ([]rankedEntry, error) {
	if limit == 0 || limit > maxLeaderboardRead {
		limit = maxLeaderboardRead
	}
	all, err := l.allRanked(board)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	idx := sort.Search(len(all), func(i int) bool { return all[i].rating <= target })
	if idx >= len(all) {
		idx = len(all) - 1
	}
	half := int(limit) / 2
	start := max(0, idx-half)
	if start+int(limit) > len(all) {
		start = max(0, len(all)-int(limit))
	}
	return all[start:min(start+int(limit), len(all))], nil
}

func (l *leaderboards) byMultipleRatings(board uint32, ratings []int64) ([]rankedEntry, error) {
	all, err := l.allRanked(board)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	var out []rankedEntry
	seen := map[uint64]bool{}
	for _, target := range ratings {
		idx := sort.Search(len(all), func(i int) bool { return all[i].rating <= target })
		if idx >= len(all) {
			idx = len(all) - 1
		}
		e := all[idx]
		if !seen[e.entity] {
			seen[e.entity] = true
			out = append(out, e)
		}
	}
	return out, nil
}

func (l *leaderboards) byEntities(board uint32, entities []uint64) ([]rankedEntry, error) {
	if len(entities) == 0 {
		return nil, nil
	}
	want := make(map[uint64]bool, len(entities))
	for _, id := range entities {
		want[id] = true
	}
	all, err := l.allRanked(board)
	if err != nil {
		return nil, err
	}
	var out []rankedEntry
	for _, e := range all {
		if want[e.entity] {
			out = append(out, e)
		}
	}
	return out, nil
}

// writeStatsEntry parses one bdStatsInfo (+ optional COctaneLeaderboardStatsInfo u32 or
// CTimeTrialLeaderboardStatsInfo string) from r.
func readWriteStatsEntry(r *wire.Reader) (lbEntry, byte, bool) {
	board, e1 := r.U32()
	entity, e2 := r.U64()
	wtype, e3 := r.U8()
	rating, e4 := r.I64()
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil {
		return lbEntry{}, 0, false
	}
	e := lbEntry{board: board, entity: entity, rating: rating, extraKind: extraNone}
	switch r.Next() {
	case wire.TString:
		if s, err := r.String(); err == nil {
			if len(s) > 16 {
				s = s[:16]
			}
			e.extraKind = extraStr
			e.extraStr = s
		}
	case wire.TU32:
		// Peek: if another bdStatsInfo follows, its first two values are TU32 (board) + TU64 (entity).
		// If the tag after this TU32 is NOT TU64, this TU32 is COctaneLeaderboardStatsInfo's extra column.
		afterOff := r.Off + 5
		if afterOff >= len(r.B) || r.B[afterOff] != wire.TU64 {
			if v, err := r.U32(); err == nil {
				e.extraKind = extraU32
				e.extraU32 = v
			}
		}
	}
	return e, wtype, true
}

func (t *Title) encodeLeaderboardRows(task byte, entries []rankedEntry) lobby.Response {
	now := t.now()
	return resp(wire.Rows(task, func(w *wire.Writer) uint32 {
		for _, e := range entries {
			age := uint32(0)
			if !e.updated.IsZero() && now.After(e.updated) {
				age = uint32(now.Sub(e.updated).Seconds())
			}
			name := e.name
			if len(name) > 63 {
				name = name[:63]
			}
			w.U64(e.entity).I64(e.rating).U64(e.rank).String(name).U32(age)
			switch e.extraKind {
			case extraU32:
				w.U32(e.extraU32)
			case extraStr:
				w.String(e.extraStr)
			}
		}
		return uint32(len(entries))
	}))
}

func (t *Title) stats(c *lobby.Conn, r *lobby.Request) lobby.Response {
	a := r.Args
	switch r.Task {
	case 1: // writeStats
		wrote := 0
		for a.More() {
			e, wtype, ok := readWriteStatsEntry(a)
			if !ok {
				break
			}
			// Always bind writes to the authenticated player so nobody can spoof another player's row.
			e.entity = c.OnlineID()
			e.name = c.Player().Nickname
			if err := t.lb.upsert(e, wtype); err != nil {
				c.Log().Error("ctr: leaderboard write failed", "board", e.board, "err", redact.Err(err))
				return resp(wire.Fail(wire.Failed))
			}
			wrote++
			if e.extraKind == extraStr && e.rating > 0 {
				if t.RewardsEmit != nil {
					t.RewardsEmit.RecordTimeTrial(c.Player().BaasUserID, e.board)
				}
				if t.Achievements != nil {
					go t.Achievements.RecordTimeTrial(context.Background(), c.Player().AccountID, t.now())
				}
			}
		}
		c.Log().Info("ctr: leaderboard write", "entries", wrote)
		return resp(wire.Empty(r.Task))

	case 2: // deleteStats
		board, err := a.U32()
		if err != nil {
			return resp(wire.Fail(wire.Failed))
		}
		if err := t.lb.remove(board, c.OnlineID()); err != nil {
			c.Log().Error("ctr: leaderboard delete failed", "board", board, "err", redact.Err(err))
			return resp(wire.Fail(wire.Failed))
		}
		return resp(wire.Empty(r.Task))

	case 4, 17: // readStatsByRank / readStatsByRankIncludedColumns
		board, e1 := a.U32()
		start, e2 := a.U64()
		maxRes, e3 := a.U32()
		if e1 != nil || e2 != nil || e3 != nil {
			return resp(wire.Fail(wire.Failed))
		}
		rows, err := t.lb.byRank(board, start, maxRes)
		if err != nil {
			c.Log().Error("ctr: leaderboard read failed", "task", r.Task, "board", board, "err", redact.Err(err))
			return resp(wire.Fail(wire.Failed))
		}
		return t.encodeLeaderboardRows(r.Task, rows)

	case 5: // readStatsByPivot
		board, e1 := a.U32()
		pivot, e2 := a.U64()
		maxRes, e3 := a.U32()
		if e1 != nil || e2 != nil || e3 != nil {
			return resp(wire.Fail(wire.Failed))
		}
		rows, err := t.lb.byPivot(board, pivot, maxRes)
		if err != nil {
			c.Log().Error("ctr: leaderboard pivot failed", "board", board, "err", redact.Err(err))
			return resp(wire.Fail(wire.Failed))
		}
		return t.encodeLeaderboardRows(r.Task, rows)

	case 6: // readStatsByRating
		board, e1 := a.U32()
		rating, e2 := a.I64()
		maxRes, e3 := a.U32()
		if e1 != nil || e2 != nil || e3 != nil {
			return resp(wire.Fail(wire.Failed))
		}
		rows, err := t.lb.byRating(board, rating, maxRes)
		if err != nil {
			c.Log().Error("ctr: leaderboard rating read failed", "board", board, "err", redact.Err(err))
			return resp(wire.Fail(wire.Failed))
		}
		return t.encodeLeaderboardRows(r.Task, rows)

	case 12: // readStatsByMultipleRatings
		board, e1 := a.U32()
		count, e2 := a.U32()
		if e1 != nil || e2 != nil || count > maxLeaderboardRead {
			return resp(wire.Fail(wire.Failed))
		}
		ratings := make([]int64, 0, count)
		for range count {
			v, err := a.I64()
			if err != nil {
				break
			}
			ratings = append(ratings, v)
		}
		rows, err := t.lb.byMultipleRatings(board, ratings)
		if err != nil {
			c.Log().Error("ctr: leaderboard multi-rating read failed", "board", board, "err", redact.Err(err))
			return resp(wire.Fail(wire.Failed))
		}
		return t.encodeLeaderboardRows(r.Task, rows)

	case 13, 16: // readStatsByEntityIDV2 / readStatsByEntityIDV2IncludedColumns
		board, e1 := a.U32()
		count, e2 := a.U32()
		if e1 != nil || e2 != nil || count > 512 {
			return resp(wire.Fail(wire.Failed))
		}
		entities := make([]uint64, 0, count)
		for range count {
			id, err := a.U64()
			if err != nil {
				break
			}
			entities = append(entities, id)
		}
		rows, err := t.lb.byEntities(board, entities)
		if err != nil {
			c.Log().Error("ctr: leaderboard entity read failed", "board", board, "err", redact.Err(err))
			return resp(wire.Fail(wire.Failed))
		}
		return t.encodeLeaderboardRows(r.Task, rows)
	}
	c.Log().Info("ctr: stats task not implemented", "task", r.Task)
	return resp(wire.Empty(r.Task))
}
