package ctr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestRewardsInventoryFetchCacheAndMerge(t *testing.T) {
	origCatalog := catalog
	t.Cleanup(func() { catalog = origCatalog })
	catalog = map[uint32]sku{
		100: {price: 1500, items: []uint32{10, 11}},
	}

	const (
		key    = "rw-key"
		baasID = "0011223344556677"
	)
	var (
		calls   atomic.Int32
		status  atomic.Int32
		etag    atomic.Value
		payload atomic.Value
	)
	status.Store(200)
	etag.Store(`"rev-1"`)
	payload.Store(map[string]any{
		"account": "acct-1",
		"balance": int64(250),
		"frozen":  false,
		"base":    []map[string]any{{"game_ref": "5", "slot": "character"}},
		"owned": []map[string]any{
			{"game_ref": "20", "slot": "kart"},
			{"game_ref": "sku:100", "slot": "sku"},
			{"game_ref": "0", "slot": "kart"},
			{"game_ref": "bad-ref", "slot": "kart"},
			{"game_ref": "sku:999", "slot": "sku"},
		},
	})

	rw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("X-Internal-Key") != key {
			w.WriteHeader(401)
			return
		}
		q := r.URL.Query()
		if r.URL.Path != "/internal/v1/adapter/inventory" || q.Get("game") != "crash-team-racing" || q.Get("namespace") != "switch" || q.Get("subject") != baasID {
			t.Errorf("unexpected request: %s?%s", r.URL.Path, r.URL.RawQuery)
			w.WriteHeader(400)
			return
		}
		if cur := etag.Load().(string); cur != "" && r.Header.Get("If-None-Match") == cur && status.Load() == 200 {
			w.WriteHeader(304)
			return
		}
		if cur := etag.Load().(string); cur != "" {
			w.Header().Set("ETag", cur)
		}
		w.WriteHeader(int(status.Load()))
		_ = json.NewEncoder(w).Encode(payload.Load())
	}))
	defer rw.Close()

	if NewRewardsInventory("", key, nil) != nil || NewRewardsInventory(rw.URL, "", nil) != nil {
		t.Fatal("expected nil RewardsInventory when URL or key is empty")
	}

	now := time.Date(2026, 12, 17, 19, 0, 0, 0, time.UTC)
	ri := NewRewardsInventory(rw.URL, key, nil)
	ri.now = func() time.Time { return now }

	// Nil receiver / empty subject returns nil.
	var nilRI *RewardsInventory
	if got := nilRI.Items(context.Background(), baasID); got != nil {
		t.Fatalf("nil receiver: %v", got)
	}
	if got := ri.Items(context.Background(), ""); got != nil {
		t.Fatalf("empty subject: %v", got)
	}

	// First fetch populates base + owned + sku expansion, ignoring malformed/zero/unknown refs.
	got := ri.Items(context.Background(), baasID)
	merged := mergeInventory([]uint32{1, 20}, got)
	want := []uint32{1, 5, 10, 11, 20}
	if !slices.Equal(merged, want) {
		t.Fatalf("merged=%v, want %v", merged, want)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d, want 1", calls.Load())
	}

	// Within TTL: served from cache without calling Rewards.
	now = now.Add(30 * time.Second)
	got2 := ri.Items(context.Background(), baasID)
	if !slices.Equal(mergeInventory(nil, got2), []uint32{5, 10, 11, 20}) || calls.Load() != 1 {
		t.Fatalf("expected cache hit: calls=%d got=%v", calls.Load(), got2)
	}

	// Past TTL with matching ETag: 304 extends TTL and keeps items.
	now = now.Add(31 * time.Second)
	got3 := ri.Items(context.Background(), baasID)
	if !slices.Equal(mergeInventory(nil, got3), []uint32{5, 10, 11, 20}) || calls.Load() != 2 {
		t.Fatalf("expected 304 hit: calls=%d got=%v", calls.Load(), got3)
	}

	// Outage past TTL: fail-soft returns cached items.
	now = now.Add(61 * time.Second)
	status.Store(500)
	got4 := ri.Items(context.Background(), baasID)
	if !slices.Equal(mergeInventory(nil, got4), []uint32{5, 10, 11, 20}) {
		t.Fatalf("expected stale cache on outage: got=%v", got4)
	}

	// Frozen account clears Rewards items.
	status.Store(200)
	etag.Store(`"rev-2"`)
	payload.Store(map[string]any{
		"account": "acct-1",
		"balance": int64(250),
		"frozen":  true,
		"owned":   []map[string]any{{"game_ref": "20", "slot": "kart"}},
	})
	now = now.Add(61 * time.Second)
	if got5 := ri.Items(context.Background(), baasID); len(got5) != 0 {
		t.Fatalf("frozen account should get no items, got=%v", got5)
	}

	// Unlinked account clears Rewards items.
	etag.Store(`"rev-3"`)
	payload.Store(map[string]any{"account": "", "balance": int64(0)})
	now = now.Add(61 * time.Second)
	if got6 := ri.Items(context.Background(), baasID); len(got6) != 0 {
		t.Fatalf("unlinked account should get no items, got=%v", got6)
	}
}

func TestBuyWithOwnedRespectsExternalRewards(t *testing.T) {
	origCatalog := catalog
	t.Cleanup(func() { catalog = origCatalog })
	catalog = map[uint32]sku{
		1: {price: 1000, items: []uint32{10}},
		2: {price: 500, items: []uint32{20}},
		3: {price: 1500, items: []uint32{10, 20}, parts: []uint32{1, 2}},
	}

	ws := &Wallets{Dir: t.TempDir(), Start: 600}
	extra := map[uint32]bool{10: true}

	// Buying SKU 1 alone (owned in Rewards) costs 0 and doesn't copy item 10 into local wallet.
	debit, err := ws.BuyWithOwned(42, []uint32{1}, extra)
	if err != nil || debit != 0 {
		t.Fatalf("buy owned SKU: debit=%d err=%v", debit, err)
	}
	w, err := ws.view(42)
	if err != nil {
		t.Fatal(err)
	}
	if w.Items[10] {
		t.Fatal("Rewards-owned item 10 should not be copied into local wallet")
	}

	// Buying bundle SKU 3 (parts 1 and 2) charges only for part 2 (500), and persists only item 20 locally.
	debit, err = ws.BuyWithOwned(42, []uint32{3}, extra)
	if err != nil || debit != 500 {
		t.Fatalf("buy bundle with owned part: debit=%d err=%v", debit, err)
	}
	w, err = ws.view(42)
	if err != nil {
		t.Fatal(err)
	}
	if w.Balance[coins] != 100 || !w.Items[20] || w.Items[10] {
		t.Fatalf("unexpected local wallet state: balance=%d items=%v", w.Balance[coins], w.Items)
	}
}
