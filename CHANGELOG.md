# Changelog — demonware

`git log` stays the source of truth; this file is the readable summary.

## Unreleased

- Crash Team Racing Nitro-Fueled (`openpak/prds#674`):
  - **Friend & party instant messaging (`play/messaging.go`, service 6 task 18):** implement `bdMessaging::sendGlobalInstantMessages` (plural blob + u64 recipient list) delivering push 21 to online friends in the same title.
  - **Online leaderboards (`titles/ctr/leaderboards.go`, service 4 `bdStats`):** persistent Postgres table `ctr_leaderboards` (with account erasure in `internal/erase`) implementing `writeStats` (1), `deleteStats` (2), `readStatsByRank` (4/17), `readStatsByPivot` (5), `readStatsByRating` (6), `readStatsByMultipleRatings` (12), and `readStatsByEntityIDV2` (13/16) across Time Trial (`CTimeTrialLeaderboardStatsInfo`), Online/Track (`COctaneLeaderboardStatsInfo`), and Championship/Nitro (`bdStatsInfo`) boards.
  - **Persistent player statistics (`titles/ctr/keyarchive.go`, service 15 `bdKeyArchive`):** Postgres table `ctr_key_archive` (with account erasure) implementing `write` (1), `read` (2), `readAll` (3), and `readMultipleEntityIDs` (5).
  - **Friend/private sessions & skill matchmaking (`play/games.go`, service 138):** implement `findSessionFromID` (4), `submitPerformance` (9), `getPerformanceValues` (10), and `findSessionsPaged` (13).
  - **Async matchmaking NAT gating, relay & tasks (`titles/ctr/async.go`, `titles/ctr/ctr.go`, service 145):** enforce NAT compatibility with same-LAN and `Relay.CanOffer` exceptions, prefer non-strict hosts, inject per-pair UDP relay endpoints into guests' `listen_server.host_address`, and implement `shutdownMatchMaking` (9) and `getDataCenterPreferences` (16).
  - **Marketplace, Achievements, DML, Bandwidth & Umbrella (`titles/ctr/ctr.go`, `play/play.go`, `lobby/conn.go`, `auth/auth.go`):** implement `bdMarketplace` tasks 42 (`startExchangeTransaction`) and 146 (`consumeInventoryItems`), `bdAchievementsEngine` task 5 (`activateAchievement`), `bdDML` tasks 2/3 (`getUserData`/`getUserHierarchicalData`), named `bdGroup` (28) and `bdAntiCheat` (38) handlers, clean raw-task-ID handling for `bdBandwidthTest` (service 18), and Umbrella `bdRegulationsService` HTTP endpoints (`/v1.0/regulations/`, `/v1.0/accounts/.../optouts/`).
  - **OpenPak Rewards session & Time Trial emission (`titles/ctr/rewards_emit.go`):** emit server-observed `game_sessions.crash-team-racing-nitro-fueled`, `ctr_matchmaking_sessions`, `ctr_private_sessions`, and `ctr_time_trials_submitted` events via `rewards-emit` (`REWARDS_EVENTS_*`) while keeping Wumpa Coins and client-reported `end_race` events strictly local.
- Diablo III Quick Match (`titles/diablo3/match.go`):
  - Stop hard-refusing language (`a[7]`/`f[7]`, previously misnamed `version`, populated from `nn::oe::GetDesiredLanguage()`) and region (`a[8]`/`f[8]`) differences; rank same-region and same-language games first instead, matching how the Switch client (`0x894f0`) enforces its own "Same Region Only" and "Same Language Only" toggles client-side.
  - Require `open != 0` (`a[11]`) so Quick Match does not return Invite-Only, Friends-Only, or closed Greater Rift sessions.
- Matchmaking NAT gating (`play/games.go`, `nat/relay.go`): allow incompatible NAT pairs (`strict × strict`, `strict × moderate`) when the optional UDP relay (`Relay.CanOffer`) is configured and allowed to bridge the pair.
- Optional multi-port NAT discovery (`nat/nat.go`, `NAT_ALT_LISTEN`): bind two extra UDP ports (secondary probe listener + distinct Probe-2 reply socket) so `bdNATTypeDiscoveryClient` classifies Open, Moderate, and Strict NAT accurately instead of collapsing Open NAT into Moderate on single-port `3074/udp`.
- Rich presence lookup (`play/play.go`): resolve PID fallback lookups against the online connection's `OnlineID()`.

## v0.9.0 — 2026-12-17

- Add opt-in, read-only OpenPak Rewards inventory delivery for Crash Team Racing Nitro-Fueled (`DEMONWARE_CTR_REWARDS=1` with `DEMONWARE_CTR_REWARDS_URL` / `DEMONWARE_CTR_REWARDS_KEY[_FILE]` or `REWARDS_EVENTS_*`):
  - Merges owned `game=crash-team-racing` cosmetics (decimal catalog item IDs or `sku:<id>`) into `getInventoryPaginated` (task 165) with a 60 s per-player ETag cache and fail-soft stale fallback.
  - Excludes Rewards-owned items from local Wumpa Coin pricing in `purchaseSkus` (task 154) without copying external entitlements into `ctr_wallets`.
  - Wumpa Coins and client-reported race events (service 125) remain strictly local; no `game_sessions.*` events are emitted.

## v0.8.6 — 2026-12-15

- Add NAT-compatibility gating in `play/games.go`: refuse remote `strict × strict` and `strict × moderate` matches during matchmaking searches while keeping a same-LAN exception and failing open on unknown or absent NAT types.
- Learn symmetric-NAT hosts' observed relay UDP source ports in `nat/relay.go` instead of requiring exact STUN `p.host.Port`, preventing dropped relay traffic when a host's relay port mapping differs from its STUN port.

## v0.8.5 — 2026-12-14

- Handle termination during service restarts. Allow active requests up to six seconds to finish. Long-lived connections can close at the deadline.

## v0.8.2 — 2026-11-05

- CTR (openpak/prds#117), from the 2026-11-05 hardware capture: the two tasks answered with a placeholder were service 104 task 5 (`bdMarketingComms.getMessages`, in-game promo messages) and service 193 task 16 (`bdObjectStore.getPublisherObjects`; task 8 `getPublisherObject` too). Both services are now named handlers: marketing answers zero messages, object store answers struct-shaped empty replies (it was a rows-shaped reply for struct tasks) and logs the object names asked for. Nothing is stored or sold.
- Lobby merge (push 2008) written from the client handler `msgMergeIntoLobby`; off unless `DEMONWARE_CTR_LOBBY_MERGE=1`; needs a two-player test.
- Wumpa Coins and Pit Stop purchases stay game data in `ctr_wallets` (Postgres, erased with the account), not connected to Rewards.

## v0.8.1 — 2026-11-05

- PS3 rewards events use the np link subject (the online id) in namespace `np`, which the rewards core resolves (it was the account id). The cookie field the ticket carries now comes from np-common v0.3.0 / np-account v0.4.0 (13th field of the ticket body). Docs: Pier install steps for Modern Warfare 3. Rewards core v0.17.0 has the metric `game_sessions.call-of-duty-modern-warfare-3`.

## v0.8.0 — 2026-11-05

- **PlayStation 3: Call of Duty: Modern Warfare 3 (openpak/prds#132).** New package `ps3` and `docs/ps3.md`. Off unless `DEMONWARE_PS3_TICKET_KEY` is set, so the Switch behaviour is unchanged. Sony-NP-ticket auth (np-account's Ed25519-signed ticket, checked against the account core), the Tiger/3DES lobby, MW3 tasks (publisher files, user files, stats rows, time, matchmaking create/delete, bandwidth test) and a protocol-sniffing listener that shares TCP 3074 with the Switch lobby. State in Postgres (`dw_ps3_sessions` holds only ticket hashes, `dw_ps3_files`, `dw_ps3_games`); requests logged by shape, no secrets; account erasure covers the new tables; host sessions go to rewards-emit. Protocol notes and the Tiger tables come from elliot1377/mw2-ps3-server (MIT).
- Not yet exercised by a real MW3: the hostnames, the ticket cookie np-account has to add, and the matchmaking search result are open (docs/ps3.md, "What is not known yet").

## v0.7.0 — 2026-11-04

- User data (service 29, `Shared.userData`) lives in Postgres (`dw_user_data`, keyed by title, online id and context) instead of memory; a restart loses none. Account erasure deletes it too. A failed read or write answers the task as failed. Without a database (local `DEMONWARE_ALLOW_FILE_STORE=1` runs only) it stays in memory. CTR wallets already require the database in production (JSON files only under `DEMONWARE_ALLOW_FILE_STORE=1`). Presence stays live state. (openpak/prds#85)

## v0.6.0 — 2026-11-04

- **Account erasure (openpak/prds#120).** `DELETE /internal/accounts/{account_id}/data` on the health listener (`:22611`, container network only) with `Authorization: Bearer $ACCOUNT_ERASE_KEY` (unset: 503) deletes every stored ticket (`sessions`) and CTR wallet (`ctr_wallets`) of the account and answers `{"service":"demonware","rows":N}`. The account's switch subjects come from the core (`ACCOUNT_GRPC_ADDR`, default `openpak-account:20001`, `ACCOUNT_INTERNAL_KEY`); PIDs from the stored sessions and from nx-baas. Idempotent; logs one `account erased` line. No `account_deleted` consumer (the service has none).
- Kept: nothing per player. Diablo III is publisher settings only; the lobby, NAT and relay hold only transient state.

## v0.5.1 - 2026-11-04

- Docs: unsupported methods listed so the titles page promises nothing it does not do (openpak/prds#113).

## v0.5.0 — 2026-11-03
- Per-request logging: one slog line per auth HTTP request (method, path, status, ms) via internal/httplog and one 'lobby task' line per lobby task (service, task, ms). Query strings, headers and bodies are never logged; slog default now set to the daemon logger.

## v0.4.0 — 2026-11-03

- **CTR wallets live in Postgres** (`ctr_wallets`, one row per account; Wumpa Coins, owned items, receipts). The old `ctr-wallets/<pid>.json` files are imported once at start (existing rows win) and left in place.
- The service now refuses to start without `DEMONWARE_DATABASE_URL` (local runs: `DEMONWARE_ALLOW_FILE_STORE=1`). `diablo3.json` is publisher configuration, not player state, and stays a file.

## v0.3.0 — 2026-11-03

- **Tickets live in Postgres** (`DEMONWARE_DATABASE_URL`, pool of 3). The in-memory map is only a cache; `Find` falls back to the table, so a restart loses no ticket. The old `sessions.json` is imported once. Restart test: `TEST_DATABASE_URL`.

## v0.2.1 — 2026-11-03

- Docs: why this host sends no rewards session events (joins are never observed by the server).

## v0.1.5 — 2026-10-10

- CTR async matchmaking logs each step at info level: pushes sent (event only), lobby document
  reads, host syncs (accepted, or why not: missing key, not the host, stale version), searches
  cancelled, lobbies left. First two-console test: both consoles reach Online and search, the
  host is sent 2005, nobody joins; these lines show where it stops.

## v0.1.4 — 2026-10-10

- Diablo III Quick Match (21/5) returns only the public games the search asks for: mode,
  difficulty, version, region, option and flag equal, level in the searcher's range, room for
  the party, act and quest as the query id says; closest level first. Layouts read from the
  v1441792 `main` (docs/protocol.md §6). Search lines log open/returned counts and why games
  were left out.

## v0.1.2, v0.1.3 — 2026-10-10

- CTR's LSG token comes from `prod.umbrella.demonware.net` (its own host); deployment now routes
  and certifies that name. auth logs paths it does not serve (shape only, via `redact.Path`).
- Matchmaking logs game attributes and search filters by type and value (strings and blobs by
  length, ids masked), with a log-privacy test.

## v0.1.1 — 2026-10-10

- ci: build scratch in the runner temp, not the checkout.
- Logs no longer carry pids, account or NSA ids, nicknames, tokens, tickets, pairing or search ids,
  or client addresses. Where two lines have to be matched they carry a short per-process tag
  (`redact.Tag`: keyed HMAC prefix, key random per start). Lobby task bodies are logged only with
  `DEMONWARE_TRACE_BODIES=1`. Net and URL errors drop the addresses they spell out.
- `TestLogsCarryNoPersonalData` in auth, lobby and titles/ctr fails if a known id, name or token
  reaches a log line.

## v0.1.0 — 2026-09-23

First version. Deployed to prod.

- CTR key patch (`tools/ctr-key-patch`): a data-only IPS for the final update swapping the
  embedded RSA modulus for OpenPak's, the one game patch OpenPak ships; the lobby accepts a
  lobby key wrapped with the configured signing key's public half.

- auth3 for Diablo III (5745) and Crash Team Racing Nitro-Fueled (5775): identity through
  nx-baas `/internal/switch/identity`, banned and unknown accounts refused, fail-closed;
  optional PROXY protocol v1; CTR umbrella token and signed replies.
- Lobby: hello, ticket-signed handshake, encrypted channel, task dispatch. Only tickets issued
  here open a session (no all-zero key); sessions expire and persist across restarts; banned
  accounts are disconnected within a minute.
- NAT discovery and introductions on UDP 3074 (introductions only between connected players);
  optional per-pair UDP relay.
- Shared tasks: server time, friend names, user data, rich presence, A/B testing,
  session matchmaking (21 and 138, with expiry).
- Diablo III publisher files from a JSON settings file.
- Crash Team Racing async matchmaking, Pit Stop with persistent wallets, race rewards, Pit Stop
  refresh, Window Shopping.
- Supersedes the `platforms/switch/games/crash-team-racing` feasibility study (`docs/crash-team-racing.md`).
