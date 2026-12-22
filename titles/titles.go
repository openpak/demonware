// Package titles is the registry of the games this server can host, selected by
// DEMONWARE_TITLES. Adding a game is a package under titles/ and one line here.
package titles

import (
	"context"
	"log/slog"
	"path/filepath"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/openpak/demonware"
	"github.com/openpak/demonware/internal/ach"
	"github.com/openpak/demonware/lobby"
	"github.com/openpak/demonware/nat"
	"github.com/openpak/demonware/titles/ctr"
	"github.com/openpak/demonware/titles/diablo3"
	emit "github.com/openpak/rewards-emit"
)

// Env is what a title may need from the deployment.
type Env struct {
	Ctx           context.Context // lifecycle context for background watchers
	DataDir       string
	D3Settings    string        // Diablo III publisher settings file
	CTRStart      int64         // Wumpa Coins a new CTR wallet opens with
	CTRRewardsURL string        // optional OpenPak Rewards base URL (read-only CTR inventory)
	CTRRewardsKey string        // internal/events key paired with CTRRewardsURL
	CTREmitter    *emit.Client  // optional OpenPak Rewards event emitter for CTR online sessions & time trials
	Achievements  *ach.Client   // optional OpenPak achievements core client
	Relay         *nat.Relay    // optional UDP relay for incompatible NAT pairs
	DB            *pgxpool.Pool // nil keeps CTR state in files/memory (local runs)
	Log           *slog.Logger

	// OnCTRPrivate is set by the crash-team-racing builder so shared service-138 player-count
	// updates can be forwarded to CTR's private-session Rewards tracker.
	OnCTRPrivate func(c *lobby.Conn, gameID [8]byte, players uint32)
}

// All builds each known title by slug.
var All = map[string]func(*Env) (*demonware.Title, error){
	"diablo-3": func(e *Env) (*demonware.Title, error) {
		return diablo3.New(e.D3Settings, e.Log.With("game", "diablo-3")), nil
	},
	"crash-team-racing": func(e *Env) (*demonware.Title, error) {
		l := e.Log.With("game", "crash-team-racing")
		t, ct, err := ctr.New(filepath.Join(e.DataDir, "ctr-wallets"), e.CTRStart, e.DB, l)
		if err != nil {
			return nil, err
		}
		ct.Rewards = ctr.NewRewardsInventory(e.CTRRewardsURL, e.CTRRewardsKey, l)
		if e.Relay != nil {
			ct.SetRelay(e.Relay)
		}
		if e.CTREmitter != nil {
			ct.RewardsEmit = ctr.NewSessionRewards(e.CTREmitter)
			if e.Ctx != nil {
				ct.StartWatch(e.Ctx)
			}
			e.OnCTRPrivate = ct.ObservePrivateSession
		}
		if e.Achievements != nil {
			ct.Achievements = ctr.NewAchievementReporter(e.Achievements, l)
		}
		return t, nil
	},
}
