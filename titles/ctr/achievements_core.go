package ctr

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/openpak/demonware/internal/ach"
	"github.com/openpak/demonware/redact"
)

const (
	ctrAchNetwork = "switch"
	ctrAchTitleID = "0100F9F00C696000"
	ctrAchName    = "Crash Team Racing Nitro-Fueled"
)

// AchievementsClient is the subset of openpak-achievements used by CTR.
type AchievementsClient interface {
	UpsertCatalogue(ctx context.Context, network, title, titleName string, items []ach.CatalogueItem) error
	Unlock(ctx context.Context, network, title, account string, items []ach.UnlockItem) error
}

var ctrCatalogue = []ach.CatalogueItem{
	{ID: "first_race", Name: "Start Your Engines", Description: "Finish a race in Crash Team Racing Nitro-Fueled.", Grade: "bronze", Position: 1},
	{ID: "online_race", Name: "Online Contender", Description: "Finish an online race.", Grade: "bronze", Position: 2},
	{ID: "first_win", Name: "Top of the Podium", Description: "Finish 1st place in a race.", Grade: "silver", Position: 3},
	{ID: "golden_wumpa", Name: "Golden Wumpa Hunter", Description: "Catch a Golden Wumpa during a race.", Grade: "silver", Position: 4},
	{ID: "visit_pit_stop", Name: "Window Shopping", Description: "Complete the Window Shopping Pit Stop challenge.", Grade: "bronze", Position: 5},
	{ID: "pitstop_refresh", Name: "Fresh Stock", Description: "Refresh the Pit Stop.", Grade: "bronze", Position: 6},
	{ID: "first_time_trial", Name: "Against the Clock", Description: "Submit a Time Trial leaderboard record.", Grade: "bronze", Position: 7},
}

// AchievementReporter forwards CTR bdAchievementsEngine events and server-verified
// Time Trial uploads to OpenPak's neutral achievements service.
type AchievementReporter struct {
	client AchievementsClient
	log    *slog.Logger

	catMu     sync.Mutex
	catSynced bool
}

// NewAchievementReporter builds a CTR achievements reporter. Returns nil when client is nil.
func NewAchievementReporter(client AchievementsClient, log *slog.Logger) *AchievementReporter {
	if client == nil {
		return nil
	}
	return &AchievementReporter{client: client, log: log}
}

func (r *AchievementReporter) ensureCatalogue(ctx context.Context) {
	r.catMu.Lock()
	done := r.catSynced
	r.catMu.Unlock()
	if done {
		return
	}
	if err := r.client.UpsertCatalogue(ctx, ctrAchNetwork, ctrAchTitleID, ctrAchName, ctrCatalogue); err != nil {
		if r.log != nil {
			r.log.Warn("ctr: achievements catalogue sync failed", "err", redact.Err(err))
		}
		return
	}
	r.catMu.Lock()
	r.catSynced = true
	r.catMu.Unlock()
}

// RecordEvents translates validated bdAchievementsEngine reportEvents into OpenPak achievement unlocks.
func (r *AchievementReporter) RecordEvents(ctx context.Context, accountID string, events []event, now time.Time) {
	if r == nil || accountID == "" || len(events) == 0 {
		return
	}
	seen := map[string]bool{}
	var items []ach.UnlockItem
	add := func(id, grade string, at int64) {
		if seen[id] {
			return
		}
		seen[id] = true
		if at <= 0 {
			at = now.UTC().Unix()
		}
		items = append(items, ach.UnlockItem{AchievementID: id, UnlockedUnix: at, Progress: 100, Grade: grade})
	}
	for _, e := range events {
		at := int64(e.at)
		if at <= 0 || at > now.Add(5*time.Minute).Unix() {
			at = now.UTC().Unix()
		}
		switch e.name {
		case "end_race":
			_, okTrack := raceRewards[e.values["Track"]]
			rank, secs, laps := e.values["Rank"], e.values["Time"], e.values["CompletedLap"]
			if !okTrack || rank < 1 || rank > 8 || secs == 0 || secs > 86400 || laps == 0 || laps > 100 {
				continue
			}
			add("first_race", "bronze", at)
			if e.values["Online"] != 0 {
				add("online_race", "bronze", at)
			}
			if rank == 1 {
				add("first_win", "silver", at)
			}
			if e.values["RewardGoldenWumpa"] == 1 {
				add("golden_wumpa", "silver", at)
			}
		case visitChallenge.name:
			if e.values["value"] == 1 {
				add("visit_pit_stop", "bronze", at)
			}
		case refreshName:
			if e.values["value"] == 1 {
				add("pitstop_refresh", "bronze", at)
			}
		}
	}
	if len(items) == 0 {
		return
	}
	r.ensureCatalogue(ctx)
	if err := r.client.Unlock(ctx, ctrAchNetwork, ctrAchTitleID, accountID, items); err != nil && r.log != nil {
		r.log.Warn("ctr: achievements unlock failed", "err", redact.Err(err))
	}
}

// RecordTimeTrial unlocks CTR's Time Trial achievement on a verified service-4 leaderboard upload.
func (r *AchievementReporter) RecordTimeTrial(ctx context.Context, accountID string, now time.Time) {
	if r == nil || accountID == "" {
		return
	}
	r.ensureCatalogue(ctx)
	err := r.client.Unlock(ctx, ctrAchNetwork, ctrAchTitleID, accountID, []ach.UnlockItem{
		{AchievementID: "first_time_trial", UnlockedUnix: now.UTC().Unix(), Progress: 100, Grade: "bronze"},
	})
	if err != nil && r.log != nil {
		r.log.Warn("ctr: achievements time-trial unlock failed", "err", redact.Err(err))
	}
}
