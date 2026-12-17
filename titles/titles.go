// Package titles is the registry of the games this server can host, selected by
// DEMONWARE_TITLES. Adding a game is a package under titles/ and one line here.
package titles

import (
	"log/slog"
	"path/filepath"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/openpak/demonware"
	"github.com/openpak/demonware/titles/ctr"
	"github.com/openpak/demonware/titles/diablo3"
)

// Env is what a title may need from the deployment.
type Env struct {
	DataDir       string
	D3Settings    string        // Diablo III publisher settings file
	CTRStart      int64         // Wumpa Coins a new CTR wallet opens with
	CTRRewardsURL string        // optional OpenPak Rewards base URL (read-only CTR inventory)
	CTRRewardsKey string        // internal/events key paired with CTRRewardsURL
	DB            *pgxpool.Pool // nil keeps CTR wallets in files (local runs)
	Log           *slog.Logger
}

// All builds each known title by slug.
var All = map[string]func(Env) (*demonware.Title, error){
	"diablo-3": func(e Env) (*demonware.Title, error) {
		return diablo3.New(e.D3Settings, e.Log.With("game", "diablo-3")), nil
	},
	"crash-team-racing": func(e Env) (*demonware.Title, error) {
		l := e.Log.With("game", "crash-team-racing")
		t, ct, err := ctr.New(filepath.Join(e.DataDir, "ctr-wallets"), e.CTRStart, e.DB, l)
		if err != nil {
			return nil, err
		}
		ct.Rewards = ctr.NewRewardsInventory(e.CTRRewardsURL, e.CTRRewardsKey, l)
		return t, nil
	},
}
