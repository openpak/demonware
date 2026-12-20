package play

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/openpak/demonware/account"
	"github.com/openpak/demonware/lobby"
	"github.com/openpak/demonware/nat"
	"github.com/openpak/demonware/session"
	"github.com/openpak/demonware/wire"
)

type fixture struct {
	lob    *lobby.Server
	shared *Shared
	now    time.Time
}

func newFixture() *fixture {
	lob := &lobby.Server{Log: slog.New(slog.DiscardHandler)}
	f := &fixture{lob: lob, now: time.Now()}
	f.shared = &Shared{Lobby: lob, Log: lob.Log, Now: func() time.Time { return f.now },
		games: map[[8]byte]*game{}, userData: map[dataKey][]byte{}, presence: map[presenceKey]presence{}}
	return f
}

func (f *fixture) player(pid uint64, nsa string, title uint32, ip string) *lobby.Conn {
	return f.lob.Fake(&session.Session{Title: title, Expires: time.Now().Add(time.Hour),
		Player: account.Player{PID: pid, BaasUserID: nsa, Nickname: "p" + strconv.FormatUint(pid, 10)}}, ip)
}

func (f *fixture) call(c *lobby.Conn, svc, task byte, args func(w *wire.Writer)) *wire.Reader {
	w := &wire.Writer{}
	w.B = []byte{svc}
	w.U8(task)
	if args != nil {
		args(w)
	}
	w.B = append(w.B, 0)
	r := wire.NewReader(w.B)
	r.Off = 1
	_, _ = r.U8()
	resp, ok := f.shared.Handle(c, &lobby.Request{Service: svc, Task: task, Args: r, Raw: w.B})
	if !ok {
		return nil
	}
	return wire.NewReader(resp.Body)
}

// head reads the reply envelope and returns (error, count).
func head(t *testing.T, r *wire.Reader) (uint32, uint32) {
	t.Helper()
	if _, err := r.U64(); err != nil {
		t.Fatal(err)
	}
	code, _ := r.U32()
	if code != 0 {
		return code, 0
	}
	_, _ = r.U8()
	n, _ := r.U32()
	if n > 0 {
		_, _ = r.U32()
	}
	return 0, n
}

func hostAddr(b byte) []byte { return bytes.Repeat([]byte{b}, 67) }

func writeInfo(w *wire.Writer, addr []byte, max uint32, attrs []byte, wrapped bool) {
	w.Blob(addr).U32(1).U32(max)
	if wrapped {
		w.Blob(attrs)
	} else {
		w.Raw(attrs)
	}
}

func TestDiabloGames(t *testing.T) {
	f := newFixture()
	host := f.player(1, "a1", 5745, "198.51.100.1")
	joiner := f.player(2, "a2", 5745, "198.51.100.2")
	ctrPlayer := f.player(3, "a3", 5775, "198.51.100.3")
	attrs := (&wire.Writer{}).U32(9).U8(1).B

	r := f.call(host, SvcMatchMaking, mmCreate, func(w *wire.Writer) { writeInfo(w, hostAddr(7), 4, attrs, false) })
	if code, n := head(t, r); code != 0 || n != 1 {
		t.Fatal("create", code, n)
	}
	id, _ := r.Blob()

	find := func(c *lobby.Conn) (uint32, *wire.Reader) {
		r := f.call(c, SvcMatchMaking, mmFind, func(w *wire.Writer) { w.U32(0).U32(0).U32(10) })
		_, n := head(t, r)
		return n, r
	}
	n, r := find(joiner)
	if n != 1 {
		t.Fatalf("joiner finds %d games", n)
	}
	addr, _ := r.Blob()
	gotID, _ := r.Blob()
	gt, _ := r.U32()
	max, _ := r.U32()
	players, _ := r.U32()
	rest := r.Rest()
	if !bytes.Equal(addr, hostAddr(7)) || !bytes.Equal(gotID, id) || gt != 1 || max != 4 || players != 1 ||
		!bytes.Equal(rest, attrs) {
		t.Fatalf("result %x %x %d %d %d %x", addr, gotID, gt, max, players, rest)
	}
	if n, _ := find(host); n != 0 {
		t.Fatal("host finds its own game")
	}
	if n, _ := find(ctrPlayer); n != 0 {
		t.Fatal("another title sees the game")
	}

	// Only the host may change it.
	if code, _ := head(t, f.call(joiner, SvcMatchMaking, mmPlayers, func(w *wire.Writer) {
		w.Blob(id).U32(2)
		writeInfo(w, hostAddr(7), 4, attrs, false)
	})); code == 0 {
		t.Fatal("a joiner updated the host's game")
	}
	head(t, f.call(host, SvcMatchMaking, mmPlayers, func(w *wire.Writer) {
		w.Blob(id).U32(4)
		writeInfo(w, hostAddr(7), 4, attrs, false)
	}))
	if n, _ := find(joiner); n != 0 {
		t.Fatal("a full game is offered")
	}
	head(t, f.call(host, SvcMatchMaking, mmPlayers, func(w *wire.Writer) {
		w.Blob(id).U32(2)
		writeInfo(w, hostAddr(7), 4, attrs, false)
	}))

	// A dropped host's game disappears from searches at once and from memory after the grace.
	f.lob.Drop(host)
	f.shared.Closed(host)
	if n, _ := find(joiner); n != 0 {
		t.Fatal("a hostless game is offered")
	}
	f.now = f.now.Add(hostGrace + time.Second)
	f.shared.expire()
	if f.shared.Games() != 0 {
		t.Fatal("orphaned game not reaped")
	}
}

func TestDeleteAndReserve(t *testing.T) {
	f := newFixture()
	host := f.player(1, "a1", 5745, "198.51.100.1")
	other := f.player(2, "a2", 5745, "198.51.100.2")
	r := f.call(host, SvcMatchMaking, mmReserve, nil)
	head(t, r)
	id, _ := r.Blob()
	if n, _ := head(t, f.call(other, SvcMatchMaking, mmFind, func(w *wire.Writer) { w.U32(0).U32(0).U32(0) })); n != 0 {
		t.Fatal("reserved game offered")
	}
	head(t, f.call(host, SvcMatchMaking, mmInitialize, func(w *wire.Writer) { w.Blob(id); writeInfo(w, hostAddr(1), 4, nil, false) }))
	f.call(other, SvcMatchMaking, mmDelete, func(w *wire.Writer) { w.Blob(id) })
	if f.shared.Games() != 1 {
		t.Fatal("another player deleted the game")
	}
	f.call(host, SvcMatchMaking, mmDelete, func(w *wire.Writer) { w.Blob(id) })
	if f.shared.Games() != 0 {
		t.Fatal("host could not delete its game")
	}
}

func TestFriendSessionsCTR(t *testing.T) {
	f := newFixture()
	host := f.player(1, "00000000000000a1", 5775, "198.51.100.1")
	friend := f.player(2, "00000000000000a2", 5775, "198.51.100.2")
	ctx := func(w *wire.Writer) { w.String("Delta") }
	attrs := []byte("ctr attributes")
	r := f.call(host, SvcContextMM, mmCreate, func(w *wire.Writer) { ctx(w); writeInfo(w, hostAddr(2), 8, attrs, true); w.U32(99) })
	if code, _ := head(t, r); code != 0 {
		t.Fatal("create", code)
	}
	ask := func() (uint32, *wire.Reader) {
		r := f.call(friend, SvcContextMM, mmFriends, func(w *wire.Writer) { ctx(w); w.U64(0xa1) })
		_, n := head(t, r)
		return n, r
	}
	n, r := ask()
	if n != 1 {
		t.Fatalf("%d friend games", n)
	}
	r.Blob()
	r.Blob()
	r.U32()
	r.U32()
	r.U32()
	if got := r.Rest(); !bytes.Equal(got, attrs) {
		t.Fatalf("CTR attributes must come back unwrapped: %q", got)
	}
	// The friend stays joinable while the host reconnects, then not.
	f.shared.Closed(host)
	if n, _ := ask(); n != 1 {
		t.Fatal("friend game lost during the grace")
	}
	f.now = f.now.Add(hostGrace + time.Second)
	f.shared.expire()
	if n, _ := ask(); n != 0 {
		t.Fatal("abandoned friend game still offered")
	}
}

func TestNamesPresenceUserData(t *testing.T) {
	f := newFixture()
	me := f.player(1, "00000000000000a1", 5745, "198.51.100.1")
	friend := f.player(2, "00000000000000a2", 5745, "198.51.100.2")
	f.player(3, "00000000000000a3", 5775, "198.51.100.3") // playing the other game

	r := f.call(me, SvcTitleUtils, 9, func(w *wire.Writer) { w.U64(0xa2).U64(0xa3).U64(0xa9) })
	if _, n := head(t, r); n != 1 {
		t.Fatalf("%d names", n)
	}
	if id, _ := r.U64(); id != 0xa2 {
		t.Fatal("wrong friend", id)
	}
	if name, _ := r.String(); name != "p2" {
		t.Fatal("name", name)
	}

	// Rich presence: set own, not someone else's; visible while online.
	f.call(friend, SvcPresence, 3, func(w *wire.Writer) { w.String("").U64(0).String("nintendo").U8(2).Blob([]byte("racing")) })
	f.call(me, SvcPresence, 3, func(w *wire.Writer) { w.String("").U64(0xa2).String("nintendo").U8(1).Blob([]byte("forged")) })
	get := func() (uint32, *wire.Reader) {
		r := f.call(me, SvcPresence, 5, func(w *wire.Writer) { w.String("").U32(1).U64(0xa2).String("nintendo") })
		_, n := head(t, r)
		return n, r
	}
	n, r := get()
	if n != 1 {
		t.Fatalf("%d presences", n)
	}
	r.U64()
	r.String()
	r.U8()
	if data, _ := r.Blob(); string(data) != "racing" {
		t.Fatalf("presence %q", data)
	}
	f.lob.Drop(friend)
	f.shared.Closed(friend)
	if n, _ := get(); n != 0 {
		t.Fatal("presence of a player who left")
	}

	// User data.
	f.call(me, SvcUserData, 1, func(w *wire.Writer) { w.String("ctx").Blob([]byte("hero")) })
	r = f.call(friend, SvcUserData, 4, func(w *wire.Writer) { w.String("ctx").Bool(false).U64(0xa1) })
	if _, n := head(t, r); n != 1 {
		t.Fatal("user data not returned")
	}
	r.U64()
	if d, _ := r.Blob(); string(d) != "hero" {
		t.Fatalf("user data %q", d)
	}

	// Server time and A/B testing.
	r = f.call(me, SvcTitleUtils, 6, nil)
	if _, n := head(t, r); n != 1 {
		t.Fatal("server time")
	}
	if ts, _ := r.U32(); int64(ts) != f.now.Unix() {
		t.Fatal("server time value", ts)
	}
	r = f.call(me, SvcABTesting, 1, nil)
	r.U64()
	r.U32()
	r.U8()
	sb, err := r.Struct()
	fs, _ := wire.ParsePB(sb)
	if err != nil || len(fs) != 3 || fs[0].Value != 200 || fs[1].Value != 200 || !bytes.Contains(fs[2].Data, []byte(`"ABToken":"openpak"`)) {
		t.Fatalf("A/B reply %x", sb)
	}
}

// A title's matcher decides which open games a search returns, best rank first.
func TestFindUsesTitleMatcher(t *testing.T) {
	f := newFixture()
	f.shared.Matchers = map[uint32]Matcher{5745: func(query uint32, filters, attrs []byte) (int, bool, string) {
		if attrs[1] != filters[1] { // the first u8 value must equal
			return 0, false, "mode"
		}
		return int(attrs[3]), true, "" // then the second u8 is the rank
	}}
	a := f.player(1, "00000000000000b1", 5745, "198.51.100.1")
	b := f.player(2, "00000000000000b2", 5745, "198.51.100.2")
	c := f.player(3, "00000000000000b3", 5745, "198.51.100.3")
	joiner := f.player(4, "00000000000000b4", 5745, "198.51.100.4")
	create := func(p *lobby.Conn, mode, rank byte) {
		head(t, f.call(p, SvcMatchMaking, mmCreate, func(w *wire.Writer) { writeInfo(w, hostAddr(byte(p.ID)), 4, []byte{3, mode, 3, rank}, false) }))
	}
	create(a, 1, 5)
	create(b, 2, 0) // other mode: never returned
	create(c, 1, 1)
	r := f.call(joiner, SvcMatchMaking, mmFind, func(w *wire.Writer) { w.U32(1).U32(0).U32(10).U8(1) })
	if _, n := head(t, r); n != 2 {
		t.Fatalf("found %d games, want the 2 of the searched mode", n)
	}
	_, _ = r.Blob()
	_, _ = r.Blob()
	_, _ = r.U32()
	_, _ = r.U32()
	_, _ = r.U32()
	if first, _ := r.U8(); first != 1 {
		t.Fatalf("first result has mode %d", first)
	}
	if rank, _ := r.U8(); rank != 1 {
		t.Fatalf("best-ranked game is not first (rank %d)", rank)
	}
}

func commonAddrWithNAT(localIP, pubIP [4]byte, natType byte) []byte {
	b := make([]byte, commonAddrLen)
	copy(b[0:4], localIP[:])
	b[4], b[5] = 0x02, 0x0c // port 3074
	for slot := 1; slot <= 9; slot++ {
		copy(b[slot*6:], []byte{0, 255, 0, 255, 0, 0})
	}
	copy(b[60:64], pubIP[:])
	b[64], b[65] = 0x50, 0xc3 // port 50000
	b[66] = natType
	return b
}

func TestMatchmakingNATGating(t *testing.T) {
	f := newFixture()
	hostOpen := f.player(1, "0000000000000001", 5745, "198.51.100.1")
	hostMod := f.player(2, "0000000000000002", 5745, "198.51.100.2")
	hostStrict := f.player(3, "0000000000000003", 5745, "198.51.100.3")
	hostUnknown := f.player(4, "0000000000000004", 5745, "198.51.100.4")

	create := func(c *lobby.Conn, pub [4]byte, natType byte) {
		addr := commonAddrWithNAT([4]byte{192, 168, 1, 10}, pub, natType)
		head(t, f.call(c, SvcMatchMaking, mmCreate, func(w *wire.Writer) { writeInfo(w, addr, 4, nil, false) }))
	}
	create(hostOpen, [4]byte{198, 51, 100, 1}, 1)
	create(hostMod, [4]byte{198, 51, 100, 2}, 2)
	create(hostStrict, [4]byte{198, 51, 100, 3}, 3)
	create(hostUnknown, [4]byte{198, 51, 100, 4}, 0)

	findCount := func(c *lobby.Conn) uint32 {
		r := f.call(c, SvcMatchMaking, mmFind, func(w *wire.Writer) { w.U32(0).U32(0).U32(10) })
		_, n := head(t, r)
		return n
	}

	// Unknown / absent searcher NAT fails open and sees all 4 games.
	joinUnknown := f.player(10, "0000000000000010", 5745, "203.0.113.10")
	if n := findCount(joinUnknown); n != 4 {
		t.Fatalf("unknown searcher saw %d games, want 4", n)
	}

	// Remote strict searcher refuses strict and moderate hosts (sees open + unknown = 2).
	joinStrict := f.player(11, "0000000000000011", 5745, "203.0.113.11")
	f.shared.SetPlayerNAT(joinStrict.OnlineID(), 3)
	if n := findCount(joinStrict); n != 2 {
		t.Fatalf("remote strict searcher saw %d games, want 2 (open + unknown)", n)
	}

	// Remote moderate searcher refuses strict host (sees open + moderate + unknown = 3).
	joinMod := f.player(12, "0000000000000012", 5745, "203.0.113.12")
	f.shared.SetPlayerNAT(joinMod.OnlineID(), 2)
	if n := findCount(joinMod); n != 3 {
		t.Fatalf("remote moderate searcher saw %d games, want 3 (open + moderate + unknown)", n)
	}

	// Remote open searcher sees all 4 games.
	joinOpen := f.player(13, "0000000000000013", 5745, "203.0.113.13")
	f.shared.SetPlayerNAT(joinOpen.OnlineID(), 1)
	if n := findCount(joinOpen); n != 4 {
		t.Fatalf("remote open searcher saw %d games, want 4", n)
	}

	// Same-LAN exception: strict searcher sharing hostStrict's public IP sees hostStrict too (3 games: open, unknown, same-LAN strict).
	joinSameLAN := f.player(14, "0000000000000014", 5745, "198.51.100.3")
	f.shared.SetPlayerNAT(joinSameLAN.OnlineID(), 3)
	if n := findCount(joinSameLAN); n != 3 {
		t.Fatalf("same-LAN strict searcher saw %d games, want 3 (open + unknown + same-LAN strict)", n)
	}

	// Friend session search (service 138 mmFriends) also enforces NAT compatibility.
	ctrHost := f.player(20, "0000000000000020", 5775, "198.51.100.20")
	ctrFriend := f.player(21, "0000000000000021", 5775, "203.0.113.21")
	ctrAddr := commonAddrWithNAT([4]byte{192, 168, 1, 20}, [4]byte{198, 51, 100, 20}, 3)
	head(t, f.call(ctrHost, SvcContextMM, mmCreate, func(w *wire.Writer) {
		w.String("Delta")
		writeInfo(w, ctrAddr, 8, []byte("attrs"), true)
	}))
	f.shared.SetPlayerNAT(ctrFriend.OnlineID(), 2) // moderate x strict -> refused
	r := f.call(ctrFriend, SvcContextMM, mmFriends, func(w *wire.Writer) { w.String("Delta").U64(0x20) })
	if _, n := head(t, r); n != 0 {
		t.Fatalf("friend search strict x moderate returned %d games, want 0", n)
	}
	f.shared.SetPlayerNAT(ctrFriend.OnlineID(), 1) // open x strict -> allowed
	r = f.call(ctrFriend, SvcContextMM, mmFriends, func(w *wire.Writer) { w.String("Delta").U64(0x20) })
	if _, n := head(t, r); n != 1 {
		t.Fatalf("friend search strict x open returned %d games, want 1", n)
	}

	// When the UDP relay can bridge the pair, strict x strict and strict x moderate are allowed.
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := c.LocalAddr().(*net.UDPAddr).Port
	c.Close()
	f.shared.Relay = &nat.Relay{
		IP: net.IPv4(127, 0, 0, 1), Low: port, High: port + 3,
		Allow: func(id uint64) bool { return id == joinStrict.OnlineID() },
		Log:   slog.New(slog.DiscardHandler),
	}
	if n := findCount(joinStrict); n != 4 {
		t.Fatalf("relayed strict searcher saw %d games, want all 4", n)
	}
	if n := findCount(joinMod); n != 3 {
		t.Fatalf("non-relayed moderate searcher saw %d games, want 3", n)
	}
}

func TestCTRSharedServicesAndContextMM(t *testing.T) {
	f := newFixture()
	host := f.player(1, "0000000000000001", 5775, "198.51.100.1")
	guest := f.player(2, "0000000000000002", 5775, "203.0.113.2")

	// bdDML task 3 (getUserHierarchicalData) returns 1 row with 8 base fields + 5 u32s.
	r := f.call(host, SvcDML, 3, func(w *wire.Writer) {})
	if code, n := head(t, r); code != wire.OK || n != 1 {
		t.Fatalf("dml 27/3 code=%d n=%d", code, n)
	}
	cc, err := r.String()
	if err != nil || cc != "US" {
		t.Fatalf("dml country=%q err=%v", cc, err)
	}

	// bdGroup (28), bdAntiCheat (38), bdBandwidthTest (18).
	if code, _ := head(t, f.call(host, SvcGroup, 1, func(w *wire.Writer) { w.U32(1) })); code != wire.OK {
		t.Fatalf("group 28/1 code=%d", code)
	}
	if code, _ := head(t, f.call(host, SvcAntiCheat, 6, func(w *wire.Writer) {})); code != wire.OK {
		t.Fatalf("anticheat 38/6 code=%d", code)
	}
	if code, _ := head(t, f.call(host, SvcBandwidth, 1, func(w *wire.Writer) {})); code == wire.OK {
		t.Fatalf("bandwidth 18/1 unexpectedly succeeded")
	}

	// Service 138: create, findSessionFromID (4), findSessionsPaged (13), submit/getPerformance (9/10).
	addr := commonAddrWithNAT([4]byte{192, 168, 1, 1}, [4]byte{198, 51, 100, 1}, 1)
	cr := f.call(host, SvcContextMM, mmCreate, func(w *wire.Writer) {
		w.String("octane_switch")
		writeInfo(w, addr, 8, []byte("attrs"), true)
	})
	if code, n := head(t, cr); code != wire.OK || n != 1 {
		t.Fatalf("create 138/1 code=%d n=%d", code, n)
	}
	sid, err := cr.Blob()
	if err != nil || len(sid) != 8 {
		t.Fatalf("session id err=%v len=%d", err, len(sid))
	}

	fr := f.call(guest, SvcContextMM, mmFindByID, func(w *wire.Writer) {
		w.String("octane_switch").Blob(sid)
	})
	if code, n := head(t, fr); code != wire.OK || n != 1 {
		t.Fatalf("findSessionFromID 138/4 code=%d n=%d", code, n)
	}

	pr := f.call(guest, SvcContextMM, mmFindPaged, func(w *wire.Writer) {
		w.String("octane_switch").U32(1).Bool(false).Blob(nil)
	})
	if code, n := head(t, pr); code != wire.OK || n != 1 {
		t.Fatalf("findSessionsPaged 138/13 code=%d n=%d", code, n)
	}

	if code, _ := head(t, f.call(host, SvcContextMM, mmSubmitPerf, func(w *wire.Writer) {
		w.String("octane_switch").U32(1).U64(host.OnlineID()).I64(1500)
	})); code != wire.OK {
		t.Fatalf("submitPerformance 138/9 code=%d", code)
	}
	gr := f.call(guest, SvcContextMM, mmGetPerf, func(w *wire.Writer) {
		w.String("octane_switch").U32(1).U64(host.OnlineID())
	})
	if code, n := head(t, gr); code != wire.OK || n != 1 {
		t.Fatalf("getPerformanceValues 138/10 code=%d n=%d", code, n)
	}
	pid, _ := gr.U64()
	val, err := gr.F32()
	if err != nil || pid != host.OnlineID() || val != 1500 {
		t.Fatalf("perf got id=%d val=%v err=%v", pid, val, err)
	}
}

// TestUserDataSurvivesRestart needs a scratch Postgres (TEST_DATABASE_URL); skipped otherwise.
func TestUserDataSurvivesRestart(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	open := func() *pgxpool.Pool {
		p, err := pgxpool.New(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		if err := OpenUserData(ctx, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	pool := open()
	_, _ = pool.Exec(ctx, `DELETE FROM dw_user_data WHERE pid = 4242`)
	a := &Shared{DB: pool, Log: slog.New(slog.DiscardHandler)}
	k := dataKey{title: 7, id: 4242, ctx: "profile"}
	if err := a.putUserData(k, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	pool.Close()
	pool = open() // restart: new pool, new Shared, nothing in memory
	defer pool.Close()
	b := &Shared{DB: pool, Log: slog.New(slog.DiscardHandler)}
	d, ok, err := b.getUserData(k)
	if err != nil || !ok || string(d) != "hello" {
		t.Fatalf("after restart: %q %v %v", d, ok, err)
	}
	if n, err := EraseUserData(ctx, pool, []uint64{4242}); err != nil || n != 1 {
		t.Fatalf("erase: %d %v", n, err)
	}
	if _, ok, _ := b.getUserData(k); ok {
		t.Fatal("data survived erasure")
	}
}
