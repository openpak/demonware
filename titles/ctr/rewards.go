package ctr

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openpak/demonware/redact"
	emit "github.com/openpak/rewards-emit"
)

const rewardsCacheTTL = 60 * time.Second

type cachedRewards struct {
	items   map[uint32]bool
	etag    string
	expires time.Time
}

// RewardsInventory reads a Switch player's owned CTR cosmetics from OpenPak Rewards.
// It is read-only: Wumpa Coins and client-reported race events remain strictly local.
type RewardsInventory struct {
	wallet emit.Wallet
	log    *slog.Logger
	ttl    time.Duration
	now    func() time.Time

	mu    sync.Mutex
	cache map[string]cachedRewards
}

// NewRewardsInventory returns nil when base URL or internal key is empty.
func NewRewardsInventory(baseURL, key string, log *slog.Logger) *RewardsInventory {
	baseURL = strings.TrimSpace(baseURL)
	key = strings.TrimSpace(key)
	if baseURL == "" || key == "" {
		return nil
	}
	if log == nil {
		log = slog.Default()
	}
	return &RewardsInventory{
		wallet: emit.Wallet{
			Profile: emit.Profile{Game: "crash-team-racing", Namespace: "switch", Inventory: true},
			URL:     baseURL,
			Key:     key,
		},
		log:   log,
		ttl:   rewardsCacheTTL,
		now:   time.Now,
		cache: map[string]cachedRewards{},
	}
}

// Items returns the set of CTR catalog item IDs granted by Rewards for subject (Switch BAAS ID).
// Failures are logged and fall back to the last cached set (or nil) so login and local items never break.
func (r *RewardsInventory) Items(ctx context.Context, subject string) map[uint32]bool {
	if r == nil || subject == "" || r.wallet.URL == "" || r.wallet.Key == "" {
		return nil
	}
	now := r.now()

	r.mu.Lock()
	entry, has := r.cache[subject]
	r.mu.Unlock()

	if has && now.Before(entry.expires) {
		return maps.Clone(entry.items)
	}

	reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	snap, err := r.wallet.InventoryFor(reqCtx, subject, entry.etag)
	if err != nil {
		r.log.Warn("ctr: rewards inventory unavailable", "err", redact.Err(err))
		if has {
			return maps.Clone(entry.items)
		}
		return nil
	}
	if snap.Unchanged && has {
		r.mu.Lock()
		entry.expires = now.Add(r.ttl)
		r.cache[subject] = entry
		r.mu.Unlock()
		return maps.Clone(entry.items)
	}

	items := map[uint32]bool{}
	if snap.Account != "" && !snap.Frozen {
		for _, list := range [][]emit.Ref{snap.Base, snap.Owned} {
			for _, ref := range list {
				addRewardRef(items, ref.GameRef)
			}
		}
	}

	r.mu.Lock()
	r.cache[subject] = cachedRewards{items: items, etag: snap.ETag, expires: now.Add(r.ttl)}
	r.mu.Unlock()
	return maps.Clone(items)
}

func addRewardRef(dst map[uint32]bool, ref string) {
	if rest, ok := strings.CutPrefix(ref, "sku:"); ok {
		id, err := strconv.ParseUint(rest, 10, 32)
		if err != nil || id == 0 {
			return
		}
		if k, ok := catalog[uint32(id)]; ok {
			for _, it := range k.items {
				if it != 0 {
					dst[it] = true
				}
			}
		}
		return
	}
	id, err := strconv.ParseUint(ref, 10, 32)
	if err != nil || id == 0 {
		return
	}
	dst[uint32(id)] = true
}

func mergeInventory(local []uint32, extra map[uint32]bool) []uint32 {
	if len(extra) == 0 {
		return local
	}
	seen := make(map[uint32]bool, len(local)+len(extra))
	for _, it := range local {
		seen[it] = true
	}
	for it, ok := range extra {
		if ok {
			seen[it] = true
		}
	}
	out := make([]uint32, 0, len(seen))
	for it := range seen {
		out = append(out, it)
	}
	slices.Sort(out)
	return out
}
