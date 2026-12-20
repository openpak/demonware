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

// Service 15 (bdKeyArchive): persistent per-player key-value statistics used by
// CTR's CStatisticsManager (tasks 1 write, 2 read, 3 readAll, 5 readMultipleEntityIDs).
const svcKeyArchive = 15

const keyArchiveSchema = `
CREATE TABLE IF NOT EXISTS ctr_key_archive (
  entity_id  bigint  NOT NULL,
  category   integer NOT NULL,
  key_id     integer NOT NULL,
  val        bigint  NOT NULL,
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (entity_id, category, key_id)
);`

type kaKey struct {
	entity   uint64
	category uint16
	keyID    uint16
}

type kaPair struct {
	keyID uint16
	val   int64
}

type keyArchive struct {
	db *pgxpool.Pool

	mu   sync.Mutex
	rows map[kaKey]int64
}

func newKeyArchive(db *pgxpool.Pool) (*keyArchive, error) {
	k := &keyArchive{db: db, rows: map[kaKey]int64{}}
	if db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := db.Exec(ctx, keyArchiveSchema); err != nil {
			return nil, err
		}
	}
	return k, nil
}

// EraseKeyArchive deletes all key-archive rows for onlineIDs (account erasure).
func EraseKeyArchive(ctx context.Context, db *pgxpool.Pool, onlineIDs []uint64) (int, error) {
	if db == nil || len(onlineIDs) == 0 {
		return 0, nil
	}
	ids := make([]int64, 0, len(onlineIDs))
	for _, id := range onlineIDs {
		ids = append(ids, int64(id))
	}
	tag, err := db.Exec(ctx, `DELETE FROM ctr_key_archive WHERE entity_id = ANY($1)`, ids)
	return int(tag.RowsAffected()), err
}

func applyKAWrite(cur int64, has bool, wtype byte, incoming int64) int64 {
	if !has {
		return incoming
	}
	switch wtype {
	case 1: // add
		return cur + incoming
	case 2: // max
		if incoming > cur {
			return incoming
		}
		return cur
	case 3: // min
		if incoming < cur {
			return incoming
		}
		return cur
	default: // replace (0)
		return incoming
	}
}

func (k *keyArchive) put(entity uint64, category, keyID uint16, wtype byte, val int64) error {
	if k.db == nil {
		k.mu.Lock()
		defer k.mu.Unlock()
		kk := kaKey{entity, category, keyID}
		cur, has := k.rows[kk]
		k.rows[kk] = applyKAWrite(cur, has, wtype, val)
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := k.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var cur int64
	has := true
	if err := tx.QueryRow(ctx, `SELECT val FROM ctr_key_archive WHERE entity_id=$1 AND category=$2 AND key_id=$3 FOR UPDATE`,
		int64(entity), int(category), int(keyID)).Scan(&cur); err != nil {
		has = false
	}
	next := applyKAWrite(cur, has, wtype, val)
	_, err = tx.Exec(ctx, `INSERT INTO ctr_key_archive (entity_id, category, key_id, val) VALUES ($1,$2,$3,$4)
		ON CONFLICT (entity_id, category, key_id) DO UPDATE SET val=EXCLUDED.val, updated_at=now()`,
		int64(entity), int(category), int(keyID), next)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (k *keyArchive) get(entity uint64, category uint16, keys []uint16) ([]kaPair, error) {
	if k.db == nil {
		k.mu.Lock()
		defer k.mu.Unlock()
		var out []kaPair
		if len(keys) == 0 {
			for kk, v := range k.rows {
				if kk.entity == entity && kk.category == category {
					out = append(out, kaPair{kk.keyID, v})
				}
			}
			sort.Slice(out, func(i, j int) bool { return out[i].keyID < out[j].keyID })
			return out, nil
		}
		for _, id := range keys {
			if v, ok := k.rows[kaKey{entity, category, id}]; ok {
				out = append(out, kaPair{id, v})
			}
		}
		return out, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if len(keys) == 0 {
		rows, err := k.db.Query(ctx, `SELECT key_id, val FROM ctr_key_archive WHERE entity_id=$1 AND category=$2 ORDER BY key_id ASC`,
			int64(entity), int(category))
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []kaPair
		for rows.Next() {
			var kid int
			var val int64
			if err := rows.Scan(&kid, &val); err != nil {
				return nil, err
			}
			out = append(out, kaPair{uint16(kid), val})
		}
		return out, rows.Err()
	}
	ik := make([]int32, len(keys))
	for i, id := range keys {
		ik[i] = int32(id)
	}
	rows, err := k.db.Query(ctx, `SELECT key_id, val FROM ctr_key_archive WHERE entity_id=$1 AND category=$2 AND key_id = ANY($3) ORDER BY key_id ASC`,
		int64(entity), int(category), ik)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kaPair
	for rows.Next() {
		var kid int
		var val int64
		if err := rows.Scan(&kid, &val); err != nil {
			return nil, err
		}
		out = append(out, kaPair{uint16(kid), val})
	}
	return out, rows.Err()
}

func (t *Title) keyArchiveTask(c *lobby.Conn, r *lobby.Request) lobby.Response {
	a := r.Args
	switch r.Task {
	case 1: // write(entityID, category, pairs...)
		_, e1 := a.U64() // entityID (ignored; always write caller's own archive)
		cat, e2 := a.U16()
		if e1 != nil || e2 != nil {
			return resp(wire.Fail(wire.Failed))
		}
		for a.More() {
			kid, k1 := a.U16()
			val, k2 := a.I64()
			wt, k3 := a.U8()
			if k1 != nil || k2 != nil || k3 != nil {
				break
			}
			if err := t.ka.put(c.OnlineID(), cat, kid, wt, val); err != nil {
				c.Log().Error("ctr: key archive write failed", "err", redact.Err(err))
				return resp(wire.Fail(wire.Failed))
			}
		}
		return resp(wire.Empty(r.Task))

	case 2: // read(entityID, category, readTypeBool, keyIDs...)
		entity, e1 := a.U64()
		cat, e2 := a.U16()
		_, e3 := a.Bool()
		if e1 != nil || e2 != nil || e3 != nil {
			return resp(wire.Fail(wire.Failed))
		}
		if entity == 0 {
			entity = c.OnlineID()
		}
		var keys []uint16
		for a.More() && len(keys) < 256 {
			kid, err := a.U16()
			if err != nil {
				break
			}
			keys = append(keys, kid)
		}
		pairs, err := t.ka.get(entity, cat, keys)
		if err != nil {
			c.Log().Error("ctr: key archive read failed", "err", redact.Err(err))
			return resp(wire.Fail(wire.Failed))
		}
		return resp(wire.Rows(r.Task, func(w *wire.Writer) uint32 {
			for _, p := range pairs {
				w.U16(p.keyID).I64(p.val)
			}
			return uint32(len(pairs))
		}))

	case 3: // readAll(entityID, category, readTypeBool)
		entity, e1 := a.U64()
		cat, e2 := a.U16()
		_, e3 := a.Bool()
		if e1 != nil || e2 != nil || e3 != nil {
			return resp(wire.Fail(wire.Failed))
		}
		if entity == 0 {
			entity = c.OnlineID()
		}
		pairs, err := t.ka.get(entity, cat, nil)
		if err != nil {
			c.Log().Error("ctr: key archive readAll failed", "err", redact.Err(err))
			return resp(wire.Fail(wire.Failed))
		}
		return resp(wire.Rows(r.Task, func(w *wire.Writer) uint32 {
			for _, p := range pairs {
				w.U16(p.keyID).I64(p.val)
			}
			return uint32(len(pairs))
		}))

	case 5: // readMultipleEntityIDs(numEntities, entityIDs..., category, readTypeBool, keyIDs...)
		n, err := a.U32()
		if err != nil || n > 256 {
			return resp(wire.Fail(wire.Failed))
		}
		entities := make([]uint64, 0, n)
		for range n {
			id, err := a.U64()
			if err != nil {
				return resp(wire.Fail(wire.Failed))
			}
			entities = append(entities, id)
		}
		cat, e1 := a.U16()
		_, e2 := a.Bool()
		if e1 != nil || e2 != nil {
			return resp(wire.Fail(wire.Failed))
		}
		var keys []uint16
		for a.More() && len(keys) < 256 {
			kid, err := a.U16()
			if err != nil {
				break
			}
			keys = append(keys, kid)
		}
		type entMap struct {
			id    uint64
			pairs []kaPair
		}
		var out []entMap
		for _, id := range entities {
			pairs, err := t.ka.get(id, cat, keys)
			if err != nil {
				c.Log().Error("ctr: key archive multi-read failed", "err", redact.Err(err))
				return resp(wire.Fail(wire.Failed))
			}
			if len(pairs) > 0 {
				out = append(out, entMap{id: id, pairs: pairs})
			}
		}
		return resp(wire.Rows(r.Task, func(w *wire.Writer) uint32 {
			for _, m := range out {
				w.U64(m.id).U16(uint16(len(m.pairs)))
				for _, p := range m.pairs {
					w.U16(p.keyID).I64(p.val)
				}
			}
			return uint32(len(out))
		}))
	}
	c.Log().Info("ctr: key archive task not implemented", "task", r.Task)
	return resp(wire.Empty(r.Task))
}
