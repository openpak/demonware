package ctr

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/openpak/demonware/internal/ach"
)

type fakeAchClient struct {
	mu      sync.Mutex
	upserts int
	unlocks []ach.UnlockItem
	account string
	network string
	title   string
}

func (f *fakeAchClient) UpsertCatalogue(_ context.Context, network, title, _ string, items []ach.CatalogueItem) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.upserts++
	f.network = network
	f.title = title
	return nil
}

func (f *fakeAchClient) Unlock(_ context.Context, network, title, account string, items []ach.UnlockItem) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.network = network
	f.title = title
	f.account = account
	f.unlocks = append(f.unlocks, items...)
	return nil
}

func TestAchievementReporterRecordEventsAndTimeTrial(t *testing.T) {
	fc := &fakeAchClient{}
	rep := NewAchievementReporter(fc, nil)
	now := time.Unix(1700000000, 0).UTC()
	const acct = "11111111-1111-1111-1111-111111111111"

	// Pick any valid track id from raceRewards.
	var validTrack uint64
	for k := range raceRewards {
		validTrack = k
		break
	}

	rep.RecordEvents(context.Background(), acct, []event{
		{
			name: "end_race",
			at:   uint64(now.Unix()),
			values: map[string]uint64{
				"Track":             validTrack,
				"Rank":              1,
				"Time":              120,
				"CompletedLap":      3,
				"Online":            1,
				"RewardGoldenWumpa": 1,
			},
		},
		{name: visitChallenge.name, at: uint64(now.Unix()), values: map[string]uint64{"value": 1}},
		{name: refreshName, at: uint64(now.Unix()), values: map[string]uint64{"value": 1}},
	}, now)
	rep.RecordTimeTrial(context.Background(), acct, now)

	if fc.upserts != 1 {
		t.Fatalf("catalogue upserts=%d, want 1", fc.upserts)
	}
	if fc.network != "switch" || fc.title != "0100F9F00C696000" || fc.account != acct {
		t.Fatalf("target=%s/%s acct=%s", fc.network, fc.title, fc.account)
	}
	got := map[string]bool{}
	for _, u := range fc.unlocks {
		got[u.AchievementID] = true
	}
	for _, want := range []string{"first_race", "online_race", "first_win", "golden_wumpa", "visit_pit_stop", "pitstop_refresh", "first_time_trial"} {
		if !got[want] {
			t.Errorf("missing expected unlock %q (got %v)", want, got)
		}
	}

	// Empty account ID (local open mode) is ignored without error.
	before := len(fc.unlocks)
	rep.RecordTimeTrial(context.Background(), "", now)
	if len(fc.unlocks) != before {
		t.Fatalf("empty account id should not unlock")
	}
}
