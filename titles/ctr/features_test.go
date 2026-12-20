package ctr

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/openpak/demonware/account"
	"github.com/openpak/demonware/lobby"
	"github.com/openpak/demonware/nat"
	"github.com/openpak/demonware/session"
	"github.com/openpak/demonware/wire"
	emit "github.com/openpak/rewards-emit"
)

type fakeEmitSink struct {
	events []emit.Event
}

func (f *fakeEmitSink) Event(ev emit.Event) { f.events = append(f.events, ev) }

func replyHead(t *testing.T, body []byte) (*wire.Reader, uint32, uint32) {
	t.Helper()
	r := wire.NewReader(body)
	if _, err := r.U64(); err != nil {
		t.Fatal(err)
	}
	code, err := r.U32()
	if err != nil {
		t.Fatal(err)
	}
	if code != wire.OK {
		return r, code, 0
	}
	if _, err := r.U8(); err != nil {
		t.Fatal(err)
	}
	n, err := r.U32()
	if err != nil {
		t.Fatal(err)
	}
	if n > 0 {
		if _, err := r.U32(); err != nil {
			t.Fatal(err)
		}
	}
	return r, code, n
}

func commonAddrWithNAT(localIP, pubIP [4]byte, natType byte) []byte {
	b := make([]byte, 67)
	copy(b[0:4], localIP[:])
	binary.LittleEndian.PutUint16(b[4:6], 3074)
	for slot := 1; slot <= 9; slot++ {
		copy(b[slot*6:slot*6+4], []byte{0, 255, 0, 255})
	}
	copy(b[60:64], pubIP[:])
	binary.LittleEndian.PutUint16(b[64:66], 3074)
	b[66] = natType
	return b
}

func TestLeaderboardsAndTimeTrials(t *testing.T) {
	_, ct, err := New(t.TempDir(), 0, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	sink := &fakeEmitSink{}
	ct.RewardsEmit = NewSessionRewards(sink)

	lob := &lobby.Server{Log: slog.New(slog.DiscardHandler)}
	p1 := lob.Fake(&session.Session{Title: 5775, Expires: time.Now().Add(time.Hour),
		Player: account.Player{PID: 1, BaasUserID: "0000000000000001", Nickname: "Crash"}}, "198.51.100.1")
	p2 := lob.Fake(&session.Session{Title: 5775, Expires: time.Now().Add(time.Hour),
		Player: account.Player{PID: 2, BaasUserID: "0000000000000002", Nickname: "Coco"}}, "198.51.100.2")
	p3 := lob.Fake(&session.Session{Title: 5775, Expires: time.Now().Add(time.Hour),
		Player: account.Player{PID: 3, BaasUserID: "0000000000000003", Nickname: "Cortex"}}, "198.51.100.3")

	// 1. Time Trial leaderboard (CTimeTrialLeaderboardStatsInfo: base + str[4]).
	// Rating = 0x7fffffff - time_ms, so higher rating = faster time = Rank 1.
	writeTT := func(c *lobby.Conn, board uint32, spoofedEntity uint64, rating int64, tag string) {
		req := request(svcStats, 1, func(w *wire.Writer) {
			w.U32(board).U64(spoofedEntity).U8(statWriteMax).I64(rating).String(tag)
		})
		resp, ok := ct.Handle(c, req)
		if !ok {
			t.Fatal("stats not handled")
		}
		if _, code, _ := replyHead(t, resp.Body); code != wire.OK {
			t.Fatalf("writeStats failed: code=%d", code)
		}
	}
	writeTT(p1, 2001, 999999, 2147400000, "CRSH") // spoofedEntity must be ignored -> bound to p1
	writeTT(p2, 2001, p2.OnlineID(), 2147420000, "COCO")
	writeTT(p3, 2001, p3.OnlineID(), 2147380000, "CRTX")
	// Worse time with STAT_WRITE_MAX must not overwrite p2's faster time.
	writeTT(p2, 2001, p2.OnlineID(), 2147350000, "COCO")

	// Read by rank (task 4): expect Coco (#1), Crash (#2), Cortex (#3).
	resp, _ := ct.Handle(p1, request(svcStats, 4, func(w *wire.Writer) {
		w.U32(2001).U64(1).U32(10).U32(0)
	}))
	r, code, n := replyHead(t, resp.Body)
	if code != wire.OK || n != 3 {
		t.Fatalf("readStatsByRank code=%d n=%d", code, n)
	}
	wantOrder := []struct {
		id     uint64
		rating int64
		rank   uint64
		name   string
		tag    string
	}{
		{p2.OnlineID(), 2147420000, 1, "Coco", "COCO"},
		{p1.OnlineID(), 2147400000, 2, "Crash", "CRSH"},
		{p3.OnlineID(), 2147380000, 3, "Cortex", "CRTX"},
	}
	for _, want := range wantOrder {
		eid, _ := r.U64()
		rat, _ := r.I64()
		rnk, _ := r.U64()
		nm, _ := r.String()
		_, _ = r.U32()
		tag, err := r.String()
		if err != nil || eid != want.id || rat != want.rating || rnk != want.rank || nm != want.name || tag != want.tag {
			t.Fatalf("got (%d,%d,%d,%q,%q,%v) want %+v", eid, rat, rnk, nm, tag, err, want)
		}
	}

	// Read by entity ID (task 13) returns true global rank.
	resp, _ = ct.Handle(p1, request(svcStats, 13, func(w *wire.Writer) {
		w.U32(2001).U32(1).U64(p3.OnlineID()).U32(0)
	}))
	r, code, n = replyHead(t, resp.Body)
	if code != wire.OK || n != 1 {
		t.Fatalf("readStatsByEntityIDV2 code=%d n=%d", code, n)
	}
	eid, _ := r.U64()
	_, _ = r.I64()
	rnk, _ := r.U64()
	if eid != p3.OnlineID() || rnk != 3 {
		t.Fatalf("entity read got id=%d rank=%d", eid, rnk)
	}

	// Read by pivot (task 5), by rating (task 6), and by multiple ratings (task 12).
	for _, tc := range []struct {
		task byte
		args func(w *wire.Writer)
	}{
		{5, func(w *wire.Writer) { w.U32(2001).U64(p1.OnlineID()).U32(2).U32(0) }},
		{6, func(w *wire.Writer) { w.U32(2001).I64(2147400000).U32(2).U32(0) }},
		{12, func(w *wire.Writer) { w.U32(2001).U32(2).I64(2147420000).I64(2147380000).U32(0) }},
	} {
		resp, _ = ct.Handle(p1, request(svcStats, tc.task, tc.args))
		if _, code, n := replyHead(t, resp.Body); code != wire.OK || n == 0 {
			t.Fatalf("stats task %d failed: code=%d n=%d", tc.task, code, n)
		}
	}

	// 2. COctaneLeaderboardStatsInfo (base + u32 driver hash) + STAT_WRITE_ADD.
	ct.Handle(p1, request(svcStats, 1, func(w *wire.Writer) {
		w.U32(1000).U64(p1.OnlineID()).U8(statWriteAdd).I64(500).U32(0x1234)
	}))
	ct.Handle(p1, request(svcStats, 1, func(w *wire.Writer) {
		w.U32(1000).U64(p1.OnlineID()).U8(statWriteAdd).I64(250).U32(0x1234)
	}))
	resp, _ = ct.Handle(p1, request(svcStats, 4, func(w *wire.Writer) {
		w.U32(1000).U64(1).U32(5).U32(0)
	}))
	r, code, n = replyHead(t, resp.Body)
	if code != wire.OK || n != 1 {
		t.Fatalf("board 1000 code=%d n=%d", code, n)
	}
	_, _ = r.U64()
	rat, _ := r.I64()
	_, _ = r.U64()
	_, _ = r.String()
	_, _ = r.U32()
	driverHash, err := r.U32()
	if err != nil || rat != 750 || driverHash != 0x1234 {
		t.Fatalf("board 1000 got rating=%d hash=%#x err=%v", rat, driverHash, err)
	}

	// Delete stats (task 2).
	ct.Handle(p1, request(svcStats, 2, func(w *wire.Writer) { w.U32(1000) }))
	resp, _ = ct.Handle(p1, request(svcStats, 4, func(w *wire.Writer) { w.U32(1000).U64(1).U32(5).U32(0) }))
	if _, _, n := replyHead(t, resp.Body); n != 0 {
		t.Fatalf("deleted entry still present: %d", n)
	}

	// Time Trial rewards event emitted for valid Time Trial writes.
	if len(sink.events) == 0 || sink.events[0].Metric != metricCTRTimeTrials {
		t.Fatalf("expected ctr_time_trials_submitted event, got %+v", sink.events)
	}
}

func TestKeyArchive(t *testing.T) {
	_, ct, err := New(t.TempDir(), 0, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	lob := &lobby.Server{Log: slog.New(slog.DiscardHandler)}
	p1 := lob.Fake(&session.Session{Title: 5775, Expires: time.Now().Add(time.Hour),
		Player: account.Player{PID: 1, BaasUserID: "0000000000000001"}}, "198.51.100.1")
	p2 := lob.Fake(&session.Session{Title: 5775, Expires: time.Now().Add(time.Hour),
		Player: account.Player{PID: 2, BaasUserID: "0000000000000002"}}, "198.51.100.2")

	// Write (task 1): key 10 = 100 (replace), key 11 += 5 then += 7 (add).
	ct.Handle(p1, request(svcKeyArchive, 1, func(w *wire.Writer) {
		w.U64(p1.OnlineID()).U16(1).U16(10).I64(100).U8(0).U16(11).I64(5).U8(1)
	}))
	ct.Handle(p1, request(svcKeyArchive, 1, func(w *wire.Writer) {
		w.U64(p1.OnlineID()).U16(1).U16(11).I64(7).U8(1)
	}))
	ct.Handle(p2, request(svcKeyArchive, 1, func(w *wire.Writer) {
		w.U64(p2.OnlineID()).U16(1).U16(10).I64(250).U8(0)
	}))

	// ReadAll (task 3).
	resp, _ := ct.Handle(p1, request(svcKeyArchive, 3, func(w *wire.Writer) {
		w.U64(p1.OnlineID()).U16(1).Bool(false)
	}))
	r, code, n := replyHead(t, resp.Body)
	if code != wire.OK || n != 2 {
		t.Fatalf("readAll code=%d n=%d", code, n)
	}
	k1, _ := r.U16()
	v1, _ := r.I64()
	k2, _ := r.U16()
	v2, _ := r.I64()
	if k1 != 10 || v1 != 100 || k2 != 11 || v2 != 12 {
		t.Fatalf("readAll got (%d=%d, %d=%d)", k1, v1, k2, v2)
	}

	// Read specific keys (task 2).
	resp, _ = ct.Handle(p1, request(svcKeyArchive, 2, func(w *wire.Writer) {
		w.U64(p1.OnlineID()).U16(1).Bool(false).U16(11)
	}))
	r, code, n = replyHead(t, resp.Body)
	if code != wire.OK || n != 1 {
		t.Fatalf("read code=%d n=%d", code, n)
	}
	k, _ := r.U16()
	v, _ := r.I64()
	if k != 11 || v != 12 {
		t.Fatalf("read got %d=%d", k, v)
	}

	// ReadMultipleEntityIDs (task 5).
	resp, _ = ct.Handle(p1, request(svcKeyArchive, 5, func(w *wire.Writer) {
		w.U32(2).U64(p1.OnlineID()).U64(p2.OnlineID()).U16(1).Bool(false).U16(10)
	}))
	r, code, n = replyHead(t, resp.Body)
	if code != wire.OK || n != 2 {
		t.Fatalf("readMultiple code=%d n=%d", code, n)
	}
	id1, _ := r.U64()
	cnt1, _ := r.U16()
	rk1, _ := r.U16()
	rv1, _ := r.I64()
	if id1 != p1.OnlineID() || cnt1 != 1 || rk1 != 10 || rv1 != 100 {
		t.Fatalf("multi entry 1: %d %d %d=%d", id1, cnt1, rk1, rv1)
	}
}

func TestAsyncMatchmakingNATGatingAndRelay(t *testing.T) {
	lob := &lobby.Server{Log: slog.New(slog.DiscardHandler)}
	m := newMatcher()

	makePlayer := func(id uint64, pub [4]byte, natType byte) *lobby.Conn {
		ipStr := net.IPv4(pub[0], pub[1], pub[2], pub[3]).String()
		c := lob.Fake(&session.Session{Title: 5775, Expires: time.Now().Add(time.Hour),
			Player: account.Player{PID: id, BaasUserID: "000000000000000" + string(rune('0'+id))}}, ipStr)
		addr := commonAddrWithNAT([4]byte{192, 168, 1, byte(id)}, pub, natType)
		doc, _ := json.Marshal(map[string]any{
			"listen_server": map[string]any{
				"local_address": base64.StdEncoding.EncodeToString(addr),
				"security_id":   base64.StdEncoding.EncodeToString(make([]byte, 8)),
				"security_key":  base64.StdEncoding.EncodeToString(make([]byte, 16)),
				"nat":           int(natType),
			},
		})
		if err := m.setInfo(c, string(doc)); err != nil {
			t.Fatal(err)
		}
		return c
	}

	search := func(c *lobby.Conn) []notice {
		raw, _ := json.Marshal(map[string]any{
			"members":         []uint64{c.OnlineID()},
			"lobby_slots":     map[string]int{"min": 2, "max": 8},
			"ruleset_payload": map[string]any{"filter": map[string]any{"mode": "race"}},
		})
		s, err := m.parseSearch(c, string(raw))
		if err != nil {
			t.Fatal(err)
		}
		return m.place(s)
	}

	// Without relay, remote strict x moderate must not match.
	strictA := makePlayer(1, [4]byte{198, 51, 100, 1}, 3)
	modB := makePlayer(2, [4]byte{203, 0, 113, 2}, 2)
	if ns := search(strictA); ns != nil {
		t.Fatal("lone search created lobby")
	}
	if ns := search(modB); ns != nil {
		t.Fatalf("strict x moderate matched without relay: %+v", ns)
	}

	// With UDP relay enabled, strict x moderate matches AND the guest's host_address gets a relay slot.
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := udp.LocalAddr().(*net.UDPAddr).Port
	udp.Close()
	m.relay = &nat.Relay{
		IP: net.IPv4(127, 0, 0, 1), Low: port, High: port + 4,
		Allow: func(uint64) bool { return true },
		Log:   slog.New(slog.DiscardHandler),
	}
	strictC := makePlayer(3, [4]byte{203, 0, 113, 3}, 3)
	ns := search(strictC)
	if len(ns) != 1 || ns[0].event != evCreate {
		t.Fatalf("relayed match failed: %+v", ns)
	}
	// Non-strict host (modB) should be preferred over strictA.
	if ns[0].to != modB {
		t.Fatalf("expected non-strict player modB as host, got %v", ns[0].to.OnlineID())
	}
	lobbyID, ver := ns[0].ids[1], ns[0].ids[2]
	hostAddrB64 := m.infos[modB.ID].addr
	doc, _ := json.Marshal(map[string]any{
		"update_id": ver, "lobby_open": true, "lobby_open_for_pres_join": true,
		"player_state": map[string]int{"2": 1},
		"listen_server": map[string]any{
			"host_address": hostAddrB64, "host_player_id": modB.OnlineID(),
		},
		"team_balance": map[string]any{}, "ruleset_payload": map[string]any{}, "attachment": nil,
	})
	ok, why, joinNotices := m.sync(modB, lobbyID, ver, string(doc))
	if !ok || len(joinNotices) == 0 {
		t.Fatalf("sync failed: ok=%v why=%q notices=%d", ok, why, len(joinNotices))
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(joinNotices[0].host), &parsed); err != nil {
		t.Fatal(err)
	}
	ls := parsed["listen_server"].(map[string]any)
	guestAddr, err := base64.StdEncoding.DecodeString(ls["host_address"].(string))
	if err != nil || len(guestAddr) != 67 {
		t.Fatalf("bad guest host_address: %v len=%d", err, len(guestAddr))
	}
	if guestAddr[6] != 127 || guestAddr[7] != 0 || guestAddr[8] != 0 || guestAddr[9] != 1 {
		t.Fatalf("expected relay IP 127.0.0.1 in slot 1, got %v", guestAddr[6:10])
	}
}

func TestCTRSessionRewardsEmission(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	sink := &fakeEmitSink{}
	sr := NewSessionRewards(sink)
	sr.sessionMin = 3 * time.Minute
	sr.now = func() time.Time { return now }

	// Solo room emits nothing.
	sr.CheckMatchmaking([]roomSnapshot{{lobbyID: 1, subjects: []string{"subA"}}})
	now = now.Add(4 * time.Minute)
	sr.CheckMatchmaking([]roomSnapshot{{lobbyID: 1, subjects: []string{"subA"}}})
	if len(sink.events) != 0 {
		t.Fatalf("solo room emitted %+v", sink.events)
	}

	// 2+ connected players for 3+ minutes emits both game_sessions and ctr_matchmaking_sessions once per player.
	sr.CheckMatchmaking([]roomSnapshot{{lobbyID: 2, subjects: []string{"subA", "subB"}}})
	now = now.Add(2 * time.Minute)
	sr.CheckMatchmaking([]roomSnapshot{{lobbyID: 2, subjects: []string{"subA", "subB"}}})
	if len(sink.events) != 0 {
		t.Fatalf("emitted before 3m threshold: %+v", sink.events)
	}
	now = now.Add(2 * time.Minute)
	sr.CheckMatchmaking([]roomSnapshot{{lobbyID: 2, subjects: []string{"subA", "subB"}}})
	if len(sink.events) != 4 {
		t.Fatalf("expected 4 events (2 metrics x 2 players), got %d: %+v", len(sink.events), sink.events)
	}
	// Repeat check does not duplicate.
	now = now.Add(2 * time.Minute)
	sr.CheckMatchmaking([]roomSnapshot{{lobbyID: 2, subjects: []string{"subA", "subB"}}})
	if len(sink.events) != 4 {
		t.Fatalf("duplicated events: %d", len(sink.events))
	}

	// Private session with 2+ players emits game_sessions and ctr_private_sessions after 3m.
	gid := [8]byte{1, 2, 3, 4, 5, 6, 7, 8}
	sr.ObservePrivate(gid, "subA", 2)
	sr.CheckPrivate()
	if len(sink.events) != 4 {
		t.Fatalf("private emitted early: %d", len(sink.events))
	}
	now = now.Add(4 * time.Minute)
	sr.CheckPrivate()
	if len(sink.events) != 6 {
		t.Fatalf("expected 2 private events, got total %d: %+v", len(sink.events), sink.events)
	}
}

func TestCTRAdditionalTasks(t *testing.T) {
	_, ct, err := New(t.TempDir(), 0, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	lob := &lobby.Server{Log: slog.New(slog.DiscardHandler)}
	c := lob.Fake(&session.Session{Title: 5775, Expires: time.Now().Add(time.Hour),
		Player: account.Player{PID: 1, BaasUserID: "0000000000000001"}}, "198.51.100.1")

	// 145/9 shutdownMatchMaking returns bool(true).
	resp, ok := ct.Handle(c, request(svcAsyncMM, 9, func(w *wire.Writer) { w.U64(42) }))
	if !ok {
		t.Fatal("145/9 unhandled")
	}
	r, code, n := replyHead(t, resp.Body)
	if code != wire.OK || n != 1 {
		t.Fatalf("145/9 code=%d n=%d", code, n)
	}
	if b, err := r.Bool(); err != nil || !b {
		t.Fatalf("145/9 bool=%v err=%v", b, err)
	}

	// 145/16 getDataCenterPreferences.
	resp, ok = ct.Handle(c, request(svcAsyncMM, 16, func(w *wire.Writer) {}))
	if !ok {
		t.Fatal("145/16 unhandled")
	}
	if _, code, _ := replyHead(t, resp.Body); code != wire.OK {
		t.Fatalf("145/16 code=%d", code)
	}

	// 80/42 startExchangeTransaction returns a transaction id string.
	resp, ok = ct.Handle(c, request(svcMarketplace, 42, func(w *wire.Writer) {
		w.String(marketContext).String("nintendo")
	}))
	if !ok {
		t.Fatal("80/42 unhandled")
	}
	r, code, n = replyHead(t, resp.Body)
	if code != wire.OK || n != 1 {
		t.Fatalf("80/42 code=%d n=%d", code, n)
	}
	if tx, err := r.String(); err != nil || tx == "" {
		t.Fatalf("80/42 tx=%q err=%v", tx, err)
	}

	// 80/146 consumeInventoryItems.
	resp, ok = ct.Handle(c, request(svcMarketplace, 146, func(w *wire.Writer) {}))
	if !ok {
		t.Fatal("80/146 unhandled")
	}
	if _, code, _ := replyHead(t, resp.Body); code != wire.OK {
		t.Fatalf("80/146 code=%d", code)
	}

	// 125/5 activateAchievement returns struct reply.
	resp, ok = ct.Handle(c, request(svcAchievements, 5, func(w *wire.Writer) { w.Struct(nil) }))
	if !ok || len(resp.Body) == 0 {
		t.Fatal("125/5 unhandled")
	}
}
