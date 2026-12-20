package ctr

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	emit "github.com/openpak/rewards-emit"
)

const (
	metricCTRSession     = "game_sessions.crash-team-racing-nitro-fueled"
	metricCTRMatchmaking = "ctr_matchmaking_sessions"
	metricCTRPrivate     = "ctr_private_sessions"
	metricCTRTimeTrials  = "ctr_time_trials_submitted"
)

type emitSink interface {
	Event(ev emit.Event)
}

// SessionRewards emits server-observed Crash Team Racing Nitro-Fueled events to OpenPak Rewards:
//   - game_sessions.crash-team-racing-nitro-fueled & ctr_matchmaking_sessions after 2+ distinct
//     players stay connected in an async matchmaking lobby (service 145) for SessionMin (default 3m).
//   - game_sessions.crash-team-racing-nitro-fueled & ctr_private_sessions after a host's friend
//     session (service 138) stays active with 2+ players for SessionMin.
//   - ctr_time_trials_submitted when a player posts a valid Time Trial leaderboard record (service 4).
//
// Wumpa Coins and client-reported end_race events (service 125) never emit Rewards events.
type SessionRewards struct {
	sink       emitSink
	sessionMin time.Duration
	now        func() time.Time

	mu      sync.Mutex
	mmSince map[mmMember]time.Time
	mmSent  map[mmMember]bool

	priv map[[8]byte]*privTrack
}

type mmMember struct {
	lobbyID uint64
	subject string
}

type privTrack struct {
	subject string
	since   time.Time
	sent    bool
}

// NewSessionRewards builds a Rewards emitter for CTR. Returns nil when sink is nil.
func NewSessionRewards(sink emitSink) *SessionRewards {
	if sink == nil {
		return nil
	}
	minDur := 3 * time.Minute
	if raw := os.Getenv("REWARDS_SESSION_MIN"); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			minDur = d
		}
	}
	return &SessionRewards{
		sink:       sink,
		sessionMin: minDur,
		now:        time.Now,
		mmSince:    map[mmMember]time.Time{},
		mmSent:     map[mmMember]bool{},
		priv:       map[[8]byte]*privTrack{},
	}
}

// Watch periodically inspects active async matchmaking lobbies and private friend sessions.
func (r *SessionRewards) Watch(ctx context.Context, m *matcher) {
	if r == nil || m == nil {
		return
	}
	tick := time.NewTicker(20 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			r.CheckMatchmaking(m.activeSnapshots())
			r.CheckPrivate()
		}
	}
}

type roomSnapshot struct {
	lobbyID  uint64
	subjects []string // distinct connected BAAS subjects in this room
}

// CheckMatchmaking advances timers for active 2+ player matchmaking lobbies and emits once a
// player reaches sessionMin.
func (r *SessionRewards) CheckMatchmaking(rooms []roomSnapshot) {
	if r == nil {
		return
	}
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()

	live := map[mmMember]bool{}
	for _, rm := range rooms {
		if len(rm.subjects) < 2 {
			continue
		}
		for _, sub := range rm.subjects {
			if sub == "" {
				continue
			}
			k := mmMember{lobbyID: rm.lobbyID, subject: sub}
			live[k] = true
			if r.mmSent[k] {
				continue
			}
			first, ok := r.mmSince[k]
			if !ok {
				r.mmSince[k] = now
				continue
			}
			if now.Sub(first) < r.sessionMin {
				continue
			}
			r.mmSent[k] = true
			key := "ctr:mm:" + strconv.FormatUint(rm.lobbyID, 10)
			id := emit.Identity{Namespace: "switch", Subject: sub}
			r.sink.Event(emit.Event{
				ID:     fmt.Sprintf("ctr:session:mm:%d:%s", rm.lobbyID, sub),
				Metric: metricCTRSession,
				Delta:  1,
				Player: &id,
				Keys:   []string{key},
				At:     now.UTC(),
			})
			r.sink.Event(emit.Event{
				ID:     fmt.Sprintf("ctr:mm:%d:%s", rm.lobbyID, sub),
				Metric: metricCTRMatchmaking,
				Delta:  1,
				Player: &id,
				Keys:   []string{key},
				At:     now.UTC(),
			})
		}
	}
	for k := range r.mmSince {
		if !live[k] {
			delete(r.mmSince, k)
			delete(r.mmSent, k)
		}
	}
}

// ObservePrivate updates tracking for a service-138 private/friend session.
func (r *SessionRewards) ObservePrivate(gameID [8]byte, subject string, players uint32) {
	if r == nil || subject == "" {
		return
	}
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if players < 2 {
		delete(r.priv, gameID)
		return
	}
	if _, ok := r.priv[gameID]; !ok {
		r.priv[gameID] = &privTrack{subject: subject, since: now}
	}
}

// CheckPrivate emits session and private-lobby rewards once a 2+ player friend session lasts sessionMin.
func (r *SessionRewards) CheckPrivate() {
	if r == nil {
		return
	}
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	for gid, tr := range r.priv {
		if tr.sent || now.Sub(tr.since) < r.sessionMin {
			continue
		}
		tr.sent = true
		gh := hex.EncodeToString(gid[:])
		key := "ctr:priv:" + gh
		id := emit.Identity{Namespace: "switch", Subject: tr.subject}
		r.sink.Event(emit.Event{
			ID:     fmt.Sprintf("ctr:session:priv:%s:%s", gh, tr.subject),
			Metric: metricCTRSession,
			Delta:  1,
			Player: &id,
			Keys:   []string{key},
			At:     now.UTC(),
		})
		r.sink.Event(emit.Event{
			ID:     fmt.Sprintf("ctr:priv:%s:%s", gh, tr.subject),
			Metric: metricCTRPrivate,
			Delta:  1,
			Player: &id,
			Keys:   []string{key},
			At:     now.UTC(),
		})
	}
}

// RecordTimeTrial emits a distinct Time Trial track submission event for Rewards.
func (r *SessionRewards) RecordTimeTrial(subject string, boardID uint32) {
	if r == nil || subject == "" || boardID == 0 {
		return
	}
	now := r.now().UTC()
	id := emit.Identity{Namespace: "switch", Subject: subject}
	key := "ctr:tt:" + strconv.FormatUint(uint64(boardID), 10)
	r.sink.Event(emit.Event{
		ID:     fmt.Sprintf("ctr:tt:%d:%s", boardID, subject),
		Metric: metricCTRTimeTrials,
		Delta:  1,
		Player: &id,
		Keys:   []string{key},
		At:     now,
	})
}
