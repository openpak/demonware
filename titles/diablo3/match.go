package diablo3

import (
	"github.com/openpak/demonware/wire"
)

// Public-game matching (service 21 task 5), docs/protocol.md §6 "Quick Match". Positions in the
// game's attributes (after maxPlayers) and in a search's filters (after query, start, max):
const (
	aLevel      = 0  // i32, compared with the filter's level range
	aAct        = 1  // i32: 0, 100, 200, 300, 400 for Acts I-V, 3000 for Adventure Mode
	aQuest      = 2  // i32: the quest, -1 when none
	aMode       = 5  // i32: 0 normal, 1 hardcore, 2 seasonal, 3 seasonal hardcore, 4 challenge rift
	aFreeSlots  = 6  // u32: players the game still takes
	aLanguage   = 7  // i32: desired language (nn::oe::GetDesiredLanguage); client enforces Same Language Only
	aRegion     = 8  // i32: matchmaking region (0 when unset); client enforces Same Region Only
	aDifficulty = 9  // i32
	aOption     = 10 // i32: Adventure Mode tag (Bounties, Rifts, Keywardens, ...)
	aOpen       = 11 // i32: 1 when public and open for matchmaking, 0 when private/friends-only/closed
	aFlag       = 12 // i32, 0 or 1
	attrCount   = 13

	fLevel      = 0 // i32, the searcher's own
	fLevelMin   = 1 // i32
	fLevelMax   = 2 // i32
	fAct        = 3 // i32, -1 = any act
	fQuest      = 4 // i32, -1 = any quest
	fMode       = 5 // i32
	fPartySize  = 6 // u32
	fLanguage   = 7 // i32: searcher's desired language
	fRegion     = 8 // i32: searcher's matchmaking region
	fDifficulty = 9 // i32
	fOption     = 10
	fFlag       = 11
	filterCount = 12
)

// Query ids the client picks: 1 act and quest, 2 act only (Adventure Mode, or any quest),
// 3 any act.
const (
	queryActQuest = 1
	queryAct      = 2
	queryAnyAct   = 3
)

// Rank penalties keep same-region and same-language games ahead of cross-region / cross-language
// ones (and closest hero level within each tier) without refusing players whose "Same Region Only"
// / "Same Language Only" client toggles are off.
const (
	rankDiffLanguage = 1000
	rankDiffRegion   = 10000
)

// Match keeps a public game for a search the way the client's own query asks: open for public
// matchmaking, same mode (hardcore, seasonal), difficulty, option and flag, a level inside the
// searcher's range, room for the searcher's party, and the act (and quest) the query names.
// Region and language are ranked rather than hard-filtered because 21/5 never carries the client's
// "Same Region Only" / "Same Language Only" toggles and the client filters results itself when
// those toggles are on.
func Match(query uint32, filters, attrs []byte) (rank int, ok bool, why string) {
	f, okF := wire.Values(filters)
	a, okA := wire.Values(attrs)
	if !okF || !okA || len(f) < filterCount || len(a) < attrCount {
		// A layout this matcher was not written for: do not refuse a game on a guess.
		return 1 << 30, true, ""
	}
	if a[aOpen].N == 0 {
		return 0, false, "closed"
	}
	eq := func(ai, fi int, name string) bool {
		if a[ai].N != f[fi].N {
			why = name
			return false
		}
		return true
	}
	if !eq(aMode, fMode, "mode") || !eq(aDifficulty, fDifficulty, "difficulty") ||
		!eq(aOption, fOption, "option") || !eq(aFlag, fFlag, "flag") {
		return 0, false, why
	}
	if lvl := a[aLevel].N; lvl < f[fLevelMin].N || lvl > f[fLevelMax].N {
		return 0, false, "level"
	}
	if a[aFreeSlots].N < f[fPartySize].N {
		return 0, false, "room"
	}
	switch query {
	case queryActQuest:
		if !eq(aAct, fAct, "act") || !eq(aQuest, fQuest, "quest") {
			return 0, false, why
		}
	case queryAct:
		if !eq(aAct, fAct, "act") {
			return 0, false, why
		}
	}
	d := a[aLevel].N - f[fLevel].N
	if d < 0 {
		d = -d
	}
	r := int(d)
	if a[aRegion].N != f[fRegion].N {
		r += rankDiffRegion
	}
	if a[aLanguage].N != f[fLanguage].N {
		r += rankDiffLanguage
	}
	return r, true, ""
}
