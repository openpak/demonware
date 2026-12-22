// Command demonwared runs OpenPak's Demonware server: auth3 (TLS, behind Traefik), the lobby
// (TCP 3074), NAT probes and introductions (UDP 3074), an optional UDP relay and /health.
// DEMONWARE_TITLES picks the games; README.md lists every variable.
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	stdlog "log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/openpak/demonware"
	"github.com/openpak/demonware/account"
	"github.com/openpak/demonware/auth"
	"github.com/openpak/demonware/internal/ach"
	"github.com/openpak/demonware/internal/erase"
	"github.com/openpak/demonware/internal/httplog"
	"github.com/openpak/demonware/lobby"
	"github.com/openpak/demonware/nat"
	"github.com/openpak/demonware/play"
	"github.com/openpak/demonware/ps3"
	"github.com/openpak/demonware/redact"
	"github.com/openpak/demonware/session"
	"github.com/openpak/demonware/titles"
	"github.com/openpak/demonware/wire"
	emit "github.com/openpak/rewards-emit"
)

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func firstEnvOrFile(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
		if p := strings.TrimSpace(os.Getenv(k + "_FILE")); p != "" {
			if b, err := os.ReadFile(p); err == nil {
				if v := strings.TrimSpace(string(b)); v != "" {
					return v
				}
			}
		}
	}
	return ""
}

// stdLogger is the net/http server's error log, whose messages ("TLS handshake error from
// 203.0.113.7:5000: ...") name the client; addresses are scrubbed before they reach the log.
func stdLogger(l *slog.Logger) *stdlog.Logger {
	return stdlog.New(writerFunc(func(p []byte) {
		l.Debug(redact.Scrub(strings.TrimSpace(string(p))))
	}), "", 0)
}

type writerFunc func([]byte)

func (f writerFunc) Write(p []byte) (int, error) { f(p); return len(p), nil }

func main() {
	level := slog.LevelInfo
	if os.Getenv("LOG_LEVEL") == "debug" {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)
	if err := run(log); err != nil {
		log.Error("demonwared", "err", redact.Err(err))
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	listeners := newHTTPGroup()
	defer listeners.stop()
	data := env("DEMONWARE_DATA", "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		return err
	}
	ttl, err := time.ParseDuration(env("DEMONWARE_SESSION_TTL", "24h"))
	if err != nil {
		return fmt.Errorf("DEMONWARE_SESSION_TTL: %w", err)
	}
	start, err := strconv.ParseInt(env("DEMONWARE_CTR_START_BALANCE", "0"), 10, 64)
	if err != nil || start < 0 {
		return errors.New("DEMONWARE_CTR_START_BALANCE: want a non-negative integer")
	}
	publicIP := net.ParseIP(os.Getenv("DEMONWARE_PUBLIC_IP")).To4()
	if publicIP == nil {
		return errors.New("DEMONWARE_PUBLIC_IP: the IPv4 address consoles reach this server on is required")
	}
	requireAccount := env("DEMONWARE_REQUIRE_ACCOUNT", "1") != "0"
	internalKey := os.Getenv("NX_INTERNAL_KEY")
	if requireAccount && internalKey == "" {
		return errors.New("NX_INTERNAL_KEY is required (or DEMONWARE_REQUIRE_ACCOUNT=0 for a local test)")
	}

	// DEMONWARE_DATABASE_URL: tickets and CTR wallets live in Postgres, so a restart loses none. Unset is an
	// error unless DEMONWARE_ALLOW_FILE_STORE=1 (local runs only).
	var sessions *session.Store
	if dbURL := os.Getenv("DEMONWARE_DATABASE_URL"); dbURL != "" {
		sessions, err = session.OpenDB(context.Background(), dbURL, filepath.Join(data, "sessions.json"), ttl)
	} else if os.Getenv("DEMONWARE_ALLOW_FILE_STORE") == "1" {
		log.Warn("DEMONWARE_DATABASE_URL unset: tickets and wallets use files (DEMONWARE_ALLOW_FILE_STORE=1)")
		sessions, err = session.Open(filepath.Join(data, "sessions.json"), ttl)
	} else {
		return errors.New("DEMONWARE_DATABASE_URL is required (DEMONWARE_ALLOW_FILE_STORE=1 for a local run)")
	}
	if err != nil {
		return fmt.Errorf("sessions: %w", err)
	}
	// Titles.
	relay := relayFromEnv(publicIP, log)
	tenv := &titles.Env{Ctx: listeners.ctx, DataDir: data, D3Settings: env("DEMONWARE_D3_SETTINGS", filepath.Join(data, "diablo3.json")),
		CTRStart: start, Relay: relay, DB: sessions.Pool(), Log: log}
	if os.Getenv("DEMONWARE_CTR_REWARDS") == "1" {
		tenv.CTRRewardsURL = firstEnv("DEMONWARE_CTR_REWARDS_URL", "REWARDS_EVENTS_URL")
		tenv.CTRRewardsKey = firstEnvOrFile("DEMONWARE_CTR_REWARDS_KEY", "REWARDS_EVENTS_KEY")
		log.Info("ctr rewards inventory configured", "enabled", tenv.CTRRewardsURL != "" && tenv.CTRRewardsKey != "")
	}
	if rw := emit.FromEnv("demonware-ctr"); rw != nil {
		tenv.CTREmitter = rw
		log.Info("ctr rewards session emitter enabled")
	}
	if achAddr := os.Getenv("DEMONWARE_ACHIEVEMENTS_ADDR"); achAddr != "" {
		achKey := firstEnvOrFile("DEMONWARE_ACHIEVEMENTS_KEY", "ACHIEVEMENTS_INTERNAL_KEY")
		achClient, err := ach.New(achAddr, achKey, nil)
		if err != nil {
			return fmt.Errorf("achievements: %w", err)
		}
		tenv.Achievements = achClient
		log.Info("ctr achievements core enabled", "addr", achAddr)
	}
	byID := map[uint32]*demonware.Title{}
	served := map[uint32]bool{}
	var names []string
	for _, slug := range strings.Split(env("DEMONWARE_TITLES", "diablo-3,crash-team-racing"), ",") {
		slug = strings.TrimSpace(slug)
		build, ok := titles.All[slug]
		if !ok {
			return fmt.Errorf("DEMONWARE_TITLES: %q is not a title this binary knows", slug)
		}
		t, err := build(tenv)
		if err != nil {
			return fmt.Errorf("%s: %w", slug, err)
		}
		byID[t.ID], served[t.ID] = t, true
		names = append(names, slug)
	}
	sort.Strings(names)

	accounts := account.New(env("NX_INTERNAL_URL", "http://127.0.0.1:20070"), internalKey)

	// Lobby and the shared services.
	lob := &lobby.Server{Sessions: sessions, Log: log.With("part", "lobby")}
	var signer *auth.Signer
	if path := os.Getenv("DEMONWARE_CTR_SIGNING_KEY"); path != "" {
		if signer, err = auth.LoadSigner(path); err != nil {
			return fmt.Errorf("DEMONWARE_CTR_SIGNING_KEY: %w", err)
		}
		// The CTR key patch swaps the game's embedded key, which the lobby also uses when it
		// wraps the lobby key, so the handshake must try OpenPak's key too.
		lob.PatchedKeys = [][]byte{signer.PublicKeyDER()}
		log.Info("ctr auth replies are signed")
	}
	shared := play.New(lob, relay, log.With("part", "play"))
	if tenv.OnCTRPrivate != nil {
		shared.OnPlayers = func(c *lobby.Conn, title uint32, _ string, gameID [8]byte, players uint32) {
			if title == session.TitleCTR {
				tenv.OnCTRPrivate(c, gameID, players)
			}
		}
	}
	if pool := sessions.Pool(); pool != nil {
		if err := play.OpenUserData(context.Background(), pool); err != nil {
			return fmt.Errorf("user data store: %w", err)
		}
		shared.DB = pool
	}
	shared.Matchers = map[uint32]play.Matcher{}
	for id, t := range byID {
		if t.Match != nil {
			shared.Matchers[id] = t.Match
		}
	}
	lob.Handle = func(c *lobby.Conn, r *lobby.Request) lobby.Response {
		if t := byID[c.Title()]; t != nil && t.Handle != nil {
			if resp, ok := t.Handle(c, r); ok {
				return resp
			}
		}
		if resp, ok := shared.Handle(c, r); ok {
			return resp
		}
		// Info, so a title's undecoded tasks show up in production: the argument shape only
		// (wire.Describe: numbers, lengths of strings and blobs, ids as "#").
		c.Log().Info("task answered with an empty success", "service", r.Service, "task", r.Task,
			"args", wire.Describe(r.Raw[min(3, len(r.Raw)):]))
		return lobby.Response{}
	}
	lob.OnClose(shared.Closed)
	lob.OnClose(func(c *lobby.Conn) {
		if t := byID[c.Title()]; t != nil && t.Closed != nil {
			t.Closed(c)
		}
	})
	// PlayStation 3 (Call of Duty: Modern Warfare 3): same port, told apart by the first bytes.
	var ps3srv *ps3.Server
	var ps3store *ps3.Store
	if keyPath := os.Getenv("DEMONWARE_PS3_TICKET_KEY"); keyPath != "" {
		ps3srv, ps3store, err = startPS3(keyPath, sessions, publicIP, requireAccount, log)
		if err != nil {
			return fmt.Errorf("ps3: %w", err)
		}
	}
	for _, addr := range strings.Split(env("LOBBY_LISTEN", ":3074"), ",") {
		ln, err := net.Listen("tcp", strings.TrimSpace(addr))
		if err != nil {
			return fmt.Errorf("lobby: %w", err)
		}
		if ps3srv != nil {
			ln = ps3.Split(ln, ps3srv.Handle)
		}
		log.Info("lobby listening", "addr", ln.Addr().String())
		context.AfterFunc(listeners.ctx, func() { _ = ln.Close(); lob.Each(func(c *lobby.Conn) { c.Close() }) })
		go func() {
			if err := lob.Serve(ln); listeners.ctx.Err() == nil {
				log.Error("lobby stopped", "err", redact.Err(err))
				os.Exit(1)
			}
		}()
	}

	// NAT probes and introductions.
	natAddr, err := net.ResolveUDPAddr("udp4", env("NAT_LISTEN", ":3074"))
	if err != nil {
		return fmt.Errorf("NAT_LISTEN: %w", err)
	}
	udp, err := net.ListenUDP("udp4", natAddr)
	if err != nil {
		return fmt.Errorf("nat: %w", err)
	}
	natSrv := &nat.Server{Conn: udp, ServerIP: publicIP, Port: natAddr.Port, Log: log.With("part", "nat"),
		Known: func(ip net.IP) bool {
			known := false
			lob.Each(func(c *lobby.Conn) { known = known || c.RemoteIP().Equal(ip) })
			return known
		}}
	var altLogAttrs []any
	if rawAlt := strings.TrimSpace(os.Getenv("NAT_ALT_LISTEN")); rawAlt != "" {
		parts := strings.Split(rawAlt, ",")
		if len(parts) != 2 {
			return errors.New("NAT_ALT_LISTEN: want two comma-separated UDP listen addresses (e.g. :22612,:22613)")
		}
		altAddr, err := net.ResolveUDPAddr("udp4", strings.TrimSpace(parts[0]))
		if err != nil {
			return fmt.Errorf("NAT_ALT_LISTEN[0]: %w", err)
		}
		altReplyAddr, err := net.ResolveUDPAddr("udp4", strings.TrimSpace(parts[1]))
		if err != nil {
			return fmt.Errorf("NAT_ALT_LISTEN[1]: %w", err)
		}
		if altAddr.Port == 0 || altReplyAddr.Port == 0 ||
			altAddr.Port == natAddr.Port || altReplyAddr.Port == natAddr.Port || altAddr.Port == altReplyAddr.Port {
			return errors.New("NAT_ALT_LISTEN: ports must be non-zero, distinct, and different from NAT_LISTEN")
		}
		altUDP, err := net.ListenUDP("udp4", altAddr)
		if err != nil {
			return fmt.Errorf("nat alt: %w", err)
		}
		altReplyUDP, err := net.ListenUDP("udp4", altReplyAddr)
		if err != nil {
			_ = altUDP.Close()
			return fmt.Errorf("nat alt reply: %w", err)
		}
		natSrv.AltConn = altUDP
		natSrv.AltReplyConn = altReplyUDP
		natSrv.AltPort = altAddr.Port
		altLogAttrs = []any{"alt_addr", altUDP.LocalAddr().String(), "alt_reply_addr", altReplyUDP.LocalAddr().String()}
		context.AfterFunc(listeners.ctx, func() { _ = altUDP.Close(); _ = altReplyUDP.Close() })
		go func() {
			if err := natSrv.ServeAlt(); listeners.ctx.Err() == nil {
				log.Error("nat alt stopped", "err", redact.Err(err))
				os.Exit(1)
			}
		}()
		go func() {
			if err := natSrv.DrainAltReply(); listeners.ctx.Err() == nil {
				log.Error("nat alt reply stopped", "err", redact.Err(err))
				os.Exit(1)
			}
		}()
	}
	log.Info("nat listening", append([]any{"addr", udp.LocalAddr().String(), "announced", publicIP.String()}, altLogAttrs...)...)
	context.AfterFunc(listeners.ctx, func() { _ = udp.Close() })
	go func() {
		if err := natSrv.Serve(); listeners.ctx.Err() == nil {
			log.Error("nat stopped", "err", redact.Err(err))
			os.Exit(1)
		}
	}()

	// Bans and expiry: a banned account or an expired session leaves the lobby within a minute.
	go func() {
		for range time.Tick(30 * time.Second) {
			lob.Each(func(c *lobby.Conn) {
				if !time.Now().Before(c.Session.Expires) {
					c.Log().Info("session expired")
					c.Close()
					return
				}
				if !requireAccount {
					return
				}
				if err := accounts.Check(c.Player().PID); errors.Is(err, account.ErrBanned) {
					c.Log().Info("account banned: disconnected")
					sessions.Drop(c.Player().PID)
					c.Close()
				}
			})
		}
	}()

	// auth3.
	authSvc := &auth.Service{Accounts: accounts, Sessions: sessions, Titles: served, Open: !requireAccount,
		Log: log.With("part", "auth")}
	authSvc.Signer = signer
	cert, err := tls.LoadX509KeyPair(env("CERT_FILE", "demonware.pem"), env("KEY_FILE", "demonware.key"))
	if err != nil {
		return fmt.Errorf("auth certificate: %w", err)
	}
	authLn, err := net.Listen("tcp", env("AUTH_LISTEN", ":22610"))
	if err != nil {
		return fmt.Errorf("auth: %w", err)
	}
	if os.Getenv("DEMONWARE_PROXY_PROTOCOL") == "1" {
		authLn = auth.ProxyListener{Listener: authLn}
	}
	authSrv := &http.Server{
		Handler: httplog.Middleware(authSvc),
		// The games' HTTP client is an old embedded curl.
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS10},
		ReadHeaderTimeout: 15 * time.Second,
		ReadTimeout:       30 * time.Second,
		ErrorLog:          stdLogger(log),
	}
	log.Info("auth listening", "addr", authLn.Addr().String(), "proxy_protocol", os.Getenv("DEMONWARE_PROXY_PROTOCOL") == "1",
		"require_account", requireAccount, "titles", names)
	listeners.start(authSrv, func() error { return authSrv.Serve(tls.NewListener(authLn, authSrv.TLSConfig)) })

	// /health.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok", "service": "demonware", "titles": names,
			"online": lob.Online(), "games": shared.Games(),
			"logins": authSvc.Logins.Load(), "auth_refused": authSvc.Refusals.Load(),
			"lobby_refused": lob.Refused.Load(), "tasks": lob.Tasks.Load(),
			"nat_probes": natSrv.Probes.Load(), "nat_intros": natSrv.Intros.Load(),
			"ps3": ps3health(ps3srv, ps3store),
		})
	})
	eraser := &erase.Eraser{Sessions: sessions, WalletDir: filepath.Join(data, "ctr-wallets"),
		PIDOf: accounts.PIDForUser, Forget: accounts.Forget, PS3: ps3store, Log: log}
	eraseKey := os.Getenv("ACCOUNT_ERASE_KEY")
	if eraseKey != "" {
		if l, err := erase.NewCoreLinks(env("ACCOUNT_GRPC_ADDR", "openpak-account:20001"), os.Getenv("ACCOUNT_INTERNAL_KEY")); err != nil {
			log.Error("erase endpoint cannot reach the account core", "err", err)
		} else {
			eraser.Links = l
		}
	}
	mux.HandleFunc("DELETE /internal/accounts/{account_id}/data", eraser.Handler(eraseKey))
	addr := env("HEALTH_LISTEN", ":22611")
	log.Info("health listening", "addr", addr)
	listeners.listen(&http.Server{Addr: addr, Handler: mux})
	listeners.wait()
	return nil
}

// relayFromEnv builds the optional UDP relay: DEMONWARE_RELAY_PORTS=low-high and
// DEMONWARE_RELAY_FOR="*" or a comma list of online ids (empty: nobody).
func relayFromEnv(ip net.IP, log *slog.Logger) *nat.Relay {
	ports := os.Getenv("DEMONWARE_RELAY_PORTS")
	lo, hi, ok := strings.Cut(ports, "-")
	low, err1 := strconv.Atoi(lo)
	high, err2 := strconv.Atoi(hi)
	if !ok || err1 != nil || err2 != nil || low <= 0 || high < low {
		if ports != "" {
			log.Warn("DEMONWARE_RELAY_PORTS ignored: want low-high", "value", ports)
		}
		return nil
	}
	allow := map[uint64]bool{}
	all := false
	for _, f := range strings.Split(os.Getenv("DEMONWARE_RELAY_FOR"), ",") {
		f = strings.TrimSpace(f)
		if f == "*" {
			all = true
		} else if v, err := strconv.ParseUint(f, 10, 64); err == nil {
			allow[v] = true
		}
	}
	log.Info("relay enabled", "ports", ports, "everyone", all, "players", len(allow))
	return &nat.Relay{IP: ip, Low: low, High: high, Log: log.With("part", "relay"),
		Allow: func(id uint64) bool { return all || allow[id] }}
}

// startPS3 builds the PlayStation 3 server. The ticket key (DEMONWARE_PS3_TICKET_KEY) is the
// Ed25519 key np-account signs NP tickets with (the public half is all that is used);
// DEMONWARE_PS3_SECRET_FILE holds 32+ random bytes that key the lobby session keys.
func startPS3(keyPath string, sessions *session.Store, publicIP net.IP, requireAccount bool, log *slog.Logger) (*ps3.Server, *ps3.Store, error) {
	pub, err := ps3.LoadPublicKey(keyPath)
	if err != nil {
		return nil, nil, fmt.Errorf("DEMONWARE_PS3_TICKET_KEY: %w", err)
	}
	secret, err := os.ReadFile(os.Getenv("DEMONWARE_PS3_SECRET_FILE"))
	if err != nil {
		return nil, nil, fmt.Errorf("DEMONWARE_PS3_SECRET_FILE: %w", err)
	}
	store, err := ps3.NewStore(context.Background(), sessions.Pool())
	if err != nil {
		return nil, nil, fmt.Errorf("store: %w", err)
	}
	cfg := ps3.Config{Store: store, PublicKey: pub, Secret: secret, PublicIP: publicIP, Log: log}
	if requireAccount {
		accts, err := ps3.NewCoreAccounts(env("ACCOUNT_GRPC_ADDR", "openpak-account:20001"), os.Getenv("ACCOUNT_INTERNAL_KEY"))
		if err != nil {
			return nil, nil, err
		}
		cfg.Accounts = accts
	}
	if rw := emit.FromEnv("demonware-ps3"); rw != nil {
		cfg.Rewards = ps3.NewEmitRewards(context.Background(), rw, "game_sessions.call-of-duty-modern-warfare-3")
	}
	srv, err := ps3.New(cfg)
	if err != nil {
		return nil, nil, err
	}
	log.Info("ps3 enabled: Modern Warfare 3 on the shared lobby port", "rewards", cfg.Rewards != nil)
	return srv, store, nil
}

func ps3health(s *ps3.Server, st *ps3.Store) any {
	if s == nil {
		return nil
	}
	return map[string]any{"online": s.Online(), "logins": s.Logins.Load(), "refused": s.Refused.Load(),
		"tasks": s.Tasks.Load(), "games": st.Games(context.Background())}
}
